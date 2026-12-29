package bot

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

const (
	// streamDrainCap bounds active livestream utterance draining during Priority 20 deploy handoff (C6).
	streamDrainCap = 15 * time.Second
)

type managedStreamSession struct {
	sessionID   string
	workspaceID string
	vvmKey      string
	sink        *obs.OBSSink
	reading     *session.ReadingSession
}

// OBSHub returns the Bot's OBS Browser Source WebSocket Hub.
func (b *Bot) OBSHub() *obs.Hub {
	if b == nil {
		return nil
	}
	return b.obsHub
}

// EnsureStreamSession returns the active livestream ReadingSession + OBSSink for (sessionID, workspaceID),
// lazily creating and starting it and seeding any pending deploy handoff state (NextSeq, SeenMsgHashes).
func (b *Bot) EnsureStreamSession(ctx context.Context, sessionID, workspaceID string) (*session.ReadingSession, *obs.OBSSink) {
	if b == nil || sessionID == "" || b.shuttingDown.Load() {
		return nil, nil
	}

	b.streamMu.Lock()
	if existing, ok := b.streamSessions[sessionID]; ok {
		b.streamMu.Unlock()
		return existing.reading, existing.sink
	}
	b.streamMu.Unlock()

	vvmKey, pol := b.resolveStreamSessionDefaults(ctx, sessionID, workspaceID)
	sink := obs.NewOBSSink(b.obsHub, sessionID)

	var wsStore store.WorkspaceStore
	if b.store != nil {
		wsStore = b.store
	}
	resolver := session.NewWorkspaceSpeakerResolver(wsStore, sessionID, b.catalog)
	rs := session.NewReadingSession(session.ReadingSessionConfig{
		Key:         session.StreamSessionKey(workspaceID, sessionID),
		WorkspaceID: workspaceID,
		Mode:        session.SessionModeLivestream,
		Synth:       b.router,
		Sink:        sink,
		Resolver:    resolver,
		Store:       wsStore,
		Policy:      pol,
		Now:         func() time.Time { return b.nowFn() },
		Logger:      b.logger,
	})

	b.streamMu.Lock()
	if b.shuttingDown.Load() {
		b.streamMu.Unlock()
		return nil, nil
	}
	if existing, ok := b.streamSessions[sessionID]; ok {
		b.streamMu.Unlock()
		return existing.reading, existing.sink
	}
	if seed, hasSeed := b.restoredStreams[sessionID]; hasSeed {
		rs.SeedUtteranceSeq(seed.NextSeq)
		rs.SeedSeenMsgHashes(seed.SeenMsgHashes)
		delete(b.restoredStreams, sessionID)
	}
	ms := &managedStreamSession{
		sessionID:   sessionID,
		workspaceID: workspaceID,
		vvmKey:      vvmKey,
		sink:        sink,
		reading:     rs,
	}
	b.streamSessions[sessionID] = ms
	b.streamMu.Unlock()

	rs.Start()
	b.syncStreamDemand(ms, b.obsHub.ClientCount(sessionID))
	return rs, sink
}

// GetStreamSession returns an already-registered livestream ReadingSession if present.
func (b *Bot) GetStreamSession(sessionID string) *session.ReadingSession {
	if b == nil || sessionID == "" {
		return nil
	}
	b.streamMu.Lock()
	ms := b.streamSessions[sessionID]
	b.streamMu.Unlock()
	if ms == nil {
		return nil
	}
	return ms.reading
}

// RemoveStreamSession closes and unregisters a livestream session (e.g. on deletion or workspace teardown).
func (b *Bot) RemoveStreamSession(ctx context.Context, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.streamMu.Lock()
	ms := b.streamSessions[sessionID]
	delete(b.streamSessions, sessionID)
	delete(b.restoredStreams, sessionID)
	b.streamMu.Unlock()

	if ms != nil {
		_ = ms.reading.Close(ctx)
		_ = ms.sink.Close(ctx)
		b.coordinator.RemoveStreamSession(session.StreamSessionKey(ms.workspaceID, ms.sessionID))
	}
}

func (b *Bot) resolveStreamSessionDefaults(ctx context.Context, sessionID, workspaceID string) (string, session.QueuePolicy) {
	pol := session.DefaultLivestreamQueuePolicy()
	req := speech.SynthesisRequest{
		Provider: speech.ProviderVoicevox,
		StyleID:  speech.DefaultStyleID,
	}
	if b.store != nil {
		if workspaceID != "" {
			if ws, _, err := b.store.GetWorkspace(ctx, workspaceID); err == nil {
				if ws.DefaultProvider != "" {
					req.Provider = ws.DefaultProvider
				}
				req.VoiceID = ws.DefaultVoiceID
				req.StyleID = ws.DefaultStyleID
				if ws.SpeedScale > 0 {
					pol.DefaultSpeedScale = ws.SpeedScale
				}
				if ws.MaxChars > 0 {
					pol.MaxChunkRunes = ws.MaxChars
				}
			}
		}
		if sessionID != "" {
			if ss, err := b.store.GetStreamSession(ctx, sessionID); err == nil && ss != nil {
				pol.CaptionEnabled = ss.CaptionEnabled
			}
		}
	}
	return session.VVMKeyForRequest(req), pol
}

func (b *Bot) handleOBSClientCountChanged(change obs.SessionClientChange) {
	if b == nil || change.SessionID == "" || b.shuttingDown.Load() {
		return
	}
	b.touchActivity()

	if change.ClientCount > 0 {
		lCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = b.EnsureStreamSession(lCtx, change.SessionID, change.WorkspaceID)
		cancel()
	}

	b.streamMu.Lock()
	ms := b.streamSessions[change.SessionID]
	b.streamMu.Unlock()

	key := session.StreamSessionKey(change.WorkspaceID, change.SessionID)
	if ms != nil {
		b.syncStreamDemand(ms, change.ClientCount)
		return
	}
	if change.ClientCount <= 0 {
		b.coordinator.RemoveStreamSession(key)
	}
}

func (b *Bot) syncStreamDemand(ms *managedStreamSession, clientCount int) {
	if b == nil || ms == nil {
		return
	}
	key := session.StreamSessionKey(ms.workspaceID, ms.sessionID)
	b.coordinator.SetStreamSession(key, session.StreamDemand{
		WorkspaceID: ms.workspaceID,
		Audible:     clientCount > 0,
		VVMKey:      ms.vvmKey,
	})
}

func (b *Bot) nextStreamUtteranceSeq(sessionID string) uint64 {
	if b == nil || sessionID == "" {
		return 0
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	if ms, ok := b.streamSessions[sessionID]; ok {
		return ms.reading.CurrentUtteranceSeq()
	}
	if seed, ok := b.restoredStreams[sessionID]; ok {
		return seed.NextSeq
	}
	return 0
}

// drainStreamSessions drains all active livestream ReadingSessions in parallel up to streamDrainCap
// during Priority 20 Shutdown while TTS workers are still alive (C6).
func (b *Bot) drainStreamSessions(ctx context.Context) {
	if b == nil {
		return
	}
	b.streamMu.Lock()
	list := make([]*managedStreamSession, 0, len(b.streamSessions))
	for _, ms := range b.streamSessions {
		list = append(list, ms)
	}
	b.streamMu.Unlock()

	if len(list) == 0 {
		return
	}
	drainCtx, cancel := context.WithTimeout(ctx, streamDrainCap)
	defer cancel()

	var wg sync.WaitGroup
	for _, ms := range list {
		wg.Add(1)
		go func(rs *session.ReadingSession, sid string) {
			defer wg.Done()
			if err := rs.Drain(drainCtx); err != nil {
				b.logger.Warn("stream session drain did not complete before deadline",
					slog.String("session_id", sid),
					slog.Any("err", err),
				)
			}
		}(ms.reading, ms.sessionID)
	}
	wg.Wait()
}

// snapshotStreamHandoff captures NextSeq and SeenMsgHashes (zero raw chat text) for handoff.json (C6).
func (b *Bot) snapshotStreamHandoff() []HandoffStreamSession {
	if b == nil {
		return nil
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	if len(b.streamSessions) == 0 && len(b.restoredStreams) == 0 {
		return nil
	}
	out := make([]HandoffStreamSession, 0, len(b.streamSessions)+len(b.restoredStreams))
	for _, ms := range b.streamSessions {
		out = append(out, HandoffStreamSession{
			SessionID:     ms.sessionID,
			WorkspaceID:   ms.workspaceID,
			NextSeq:       ms.reading.CurrentUtteranceSeq(),
			SeenMsgHashes: ms.reading.SeenMsgHashes(),
		})
	}
	for _, seed := range b.restoredStreams {
		if _, exists := b.streamSessions[seed.SessionID]; !exists && seed.SessionID != "" {
			out = append(out, seed)
		}
	}
	return out
}

// restoreStreamHandoff seeds NextSeq and SeenMsgHashes from handoff.json on boot (C6).
func (b *Bot) restoreStreamHandoff(streams []HandoffStreamSession) {
	if b == nil || len(streams) == 0 {
		return
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	for _, st := range streams {
		if st.SessionID == "" {
			continue
		}
		if ms, exists := b.streamSessions[st.SessionID]; exists {
			ms.reading.SeedUtteranceSeq(st.NextSeq)
			ms.reading.SeedSeenMsgHashes(st.SeenMsgHashes)
			continue
		}
		b.restoredStreams[st.SessionID] = st
	}
	b.logger.Info("seeded stream session handoff state", slog.Int("stream_sessions", len(streams)))
}

// closeOBSForHandoff flushes queued frames, sends WS Close (4000 on handoff or 4010 on full stop),
// and closes all hijacked OBS WS sockets before TTS worker teardown (C6).
func (b *Bot) closeOBSForHandoff(ctx context.Context, skipHandoff bool) {
	if b == nil || b.obsHub == nil {
		return
	}
	cCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var err error
	if skipHandoff {
		err = b.obsHub.CloseAllWithCode(cCtx, obs.CloseCodeSessionClosed, "shutdown")
	} else {
		err = b.obsHub.CloseAllForHandoff(cCtx)
	}
	if err != nil {
		b.logger.Warn("obs hub close for handoff did not finish before deadline", slog.Any("err", err))
	}
}
