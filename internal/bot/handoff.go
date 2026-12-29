package bot

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
)

const (
	handoffFileName        = "handoff.json"
	handoffStateVersion    = 1
	handoffMaxAge          = 180 * time.Second
	handoffMaxFutureSkew   = 30 * time.Second
	restRecoveryMaxAge     = 5 * time.Minute
	restRecoveryLimit      = 50
	maxProcessedMessageIDs = 512
	maxCachedVoiceStates   = 2048
	maxCachedStageChannels = 512
)

// HandoffGatewayState stores the Discord Gateway session coordinates needed for Opcode 6 RESUME.
type HandoffGatewayState struct {
	SessionID string `json:"session_id"`
	Sequence  int    `json:"sequence"`
	ResumeURL string `json:"resume_url,omitempty"`
}

// HandoffVoiceSession captures one active guild VC session, its voice credentials,
// monitored-channel watermarks, and all queued unplayed utterances.
type HandoffVoiceSession struct {
	GuildID           snowflake.ID                  `json:"guild_id"`
	VoiceChannelID    snowflake.ID                  `json:"voice_channel_id"`
	TextChannelID     snowflake.ID                  `json:"text_channel_id"`
	AutoReadVCChat    bool                          `json:"auto_read_vc_chat"`
	SelfMute          bool                          `json:"self_mute"`
	SelfDeaf          bool                          `json:"self_deaf"`
	VoiceSessionID    string                        `json:"voice_session_id,omitempty"`
	VoiceEndpoint     string                        `json:"voice_endpoint,omitempty"`
	VoiceToken        string                        `json:"voice_token,omitempty"`
	VCMemberIDs       []snowflake.ID                `json:"vc_member_ids,omitempty"`
	LastSeenMessages  map[snowflake.ID]snowflake.ID `json:"last_seen_messages,omitempty"`
	PendingUtterances []speech.UtteranceTask        `json:"pending_utterances,omitempty"`
	JoinedAt          time.Time                     `json:"joined_at,omitempty"`
}

// HandoffVoiceState captures a minimal cached guild voice state entry for cache hydration after RESUME.
type HandoffVoiceState struct {
	GuildID   snowflake.ID `json:"guild_id"`
	UserID    snowflake.ID `json:"user_id"`
	ChannelID snowflake.ID `json:"channel_id"`
	IsBot     bool         `json:"is_bot,omitempty"`
}

// HandoffStageChannel captures a cached Stage channel ID for Stage-channel guard hydration after RESUME.
type HandoffStageChannel struct {
	GuildID   snowflake.ID `json:"guild_id"`
	ChannelID snowflake.ID `json:"channel_id"`
}

// HandoffStreamSession captures privacy-safe livestream session coordinates across deploys (C6).
// Raw viewer chat text and display names are NEVER persisted here.
type HandoffStreamSession struct {
	SessionID     string   `json:"session_id"`
	WorkspaceID   string   `json:"workspace_id"`
	NextSeq       uint64   `json:"next_seq"`
	SeenMsgHashes []string `json:"seen_msg_hashes,omitempty"`
}

// HandoffState is the lightweight JSON document passed across Railway container replacements via Volume.
// Keeps Version=1 with additive omitempty fields (and accepts Version 1 or 2) so both upgrades
// and rollbacks preserve Discord VC and OBS livestream handoff cleanly (C6).
type HandoffState struct {
	Version             int                    `json:"version"`
	SavedAt             time.Time              `json:"saved_at"`
	BotUserID           snowflake.ID           `json:"bot_user_id"`
	BotUser             *discord.OAuth2User    `json:"bot_user,omitempty"`
	Gateway             HandoffGatewayState    `json:"gateway"`
	Sessions            []HandoffVoiceSession  `json:"sessions,omitempty"`
	StreamSessions      []HandoffStreamSession `json:"stream_sessions,omitempty"`
	CachedVoiceStates   []HandoffVoiceState    `json:"cached_voice_states,omitempty"`
	StageChannels       []HandoffStageChannel  `json:"stage_channels,omitempty"`
	GuildMetas          []GuildMeta            `json:"guild_metas,omitempty"`
	ProcessedMessageIDs []snowflake.ID         `json:"processed_message_ids,omitempty"`
	PresencePending     bool                   `json:"presence_pending,omitempty"`
}

func isSupportedHandoffVersion(v int) bool {
	return v == handoffStateVersion || v == 2
}

// CanResume reports whether h holds valid, non-stale Gateway RESUME credentials at now.
func (h *HandoffState) CanResume(now time.Time) bool {
	if h == nil || !isSupportedHandoffVersion(h.Version) {
		return false
	}
	if strings.TrimSpace(h.Gateway.SessionID) == "" || h.Gateway.Sequence <= 0 {
		return false
	}
	return h.isFreshAt(now)
}

// HasResumableStreams reports whether h holds fresh livestream handoff sessions at now,
// independent of Discord Gateway RESUME eligibility.
func (h *HandoffState) HasResumableStreams(now time.Time) bool {
	if h == nil || !isSupportedHandoffVersion(h.Version) || len(h.StreamSessions) == 0 {
		return false
	}
	return h.isFreshAt(now)
}

func (h *HandoffState) isFreshAt(now time.Time) bool {
	if h.SavedAt.IsZero() {
		return false
	}
	age := now.UTC().Sub(h.SavedAt.UTC())
	return age >= -handoffMaxFutureSkew && age <= handoffMaxAge
}

// WriteHandoffState atomically persists state to <dataDir>/handoff.json via temp file + fsync + rename + dir fsync.
func WriteHandoffState(dataDir string, state HandoffState) error {
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("handoff: empty dataDir")
	}
	if state.Version == 0 {
		state.Version = handoffStateVersion
	}
	if state.SavedAt.IsZero() {
		state.SavedAt = time.Now().UTC()
	}
	if err := os.MkdirAll(dataDir, 0o710); err != nil {
		return fmt.Errorf("handoff: mkdir %s: %w", dataDir, err)
	}

	raw, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("handoff: marshal state: %w", err)
	}

	finalPath := filepath.Join(dataDir, handoffFileName)
	tmpPath := finalPath + ".tmp"

	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("handoff: open temp file: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("handoff: write temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("handoff: fsync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("handoff: close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("handoff: rename to %s: %w", finalPath, err)
	}
	_ = syncDir(dataDir)
	return nil
}

// ConsumeHandoffState reads and removes <dataDir>/handoff.json in a single-use consume step
// so corrupt or expired handoff snapshots can never trigger startup loops.
func ConsumeHandoffState(dataDir string) (*HandoffState, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, nil
	}
	finalPath := filepath.Join(dataDir, handoffFileName)
	raw, err := os.ReadFile(finalPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("handoff: read %s: %w", finalPath, err)
	}
	_ = os.Remove(finalPath)
	_ = syncDir(dataDir)

	var state HandoffState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("handoff: decode %s: %w", finalPath, err)
	}
	if !isSupportedHandoffVersion(state.Version) {
		return nil, fmt.Errorf("handoff: unsupported version %d", state.Version)
	}
	return &state, nil
}

// messageDedup is a bounded FIFO circular ring set used to make message ingestion idempotent across
// persisted queues, Gateway RESUME replays, REST fallback fetches, and live MESSAGE_CREATE events.
type messageDedup struct {
	mu    sync.Mutex
	cap   int
	ring  []snowflake.ID
	head  int
	count int
	seen  map[snowflake.ID]struct{}
}

func newMessageDedup(capacity int) *messageDedup {
	if capacity <= 0 {
		capacity = maxProcessedMessageIDs
	}
	return &messageDedup{
		cap:  capacity,
		ring: make([]snowflake.ID, capacity),
		seen: make(map[snowflake.ID]struct{}, capacity),
	}
}

// Has reports whether id has already been recorded without mutating the ring set.
func (d *messageDedup) Has(id snowflake.ID) bool {
	if d == nil || id == 0 {
		return false
	}
	d.mu.Lock()
	_, exists := d.seen[id]
	d.mu.Unlock()
	return exists
}

// Add records id and returns true if it had not been seen before (or if id == 0).
func (d *messageDedup) Add(id snowflake.ID) bool {
	if d == nil || id == 0 {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, exists := d.seen[id]; exists {
		return false
	}
	d.addLocked(id)
	return true
}

// Seed loads previously processed message IDs in chronological order.
func (d *messageDedup) Seed(ids []snowflake.ID) {
	if d == nil || len(ids) == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, exists := d.seen[id]; exists {
			continue
		}
		d.addLocked(id)
	}
}

func (d *messageDedup) addLocked(id snowflake.ID) {
	if d.count < d.cap {
		idx := (d.head + d.count) % d.cap
		d.ring[idx] = id
		d.count++
	} else {
		oldest := d.ring[d.head]
		delete(d.seen, oldest)
		d.ring[d.head] = id
		d.head = (d.head + 1) % d.cap
	}
	d.seen[id] = struct{}{}
}

// Snapshot returns a chronological copy of all tracked message IDs.
func (d *messageDedup) Snapshot() []snowflake.ID {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.count == 0 {
		return nil
	}
	out := make([]snowflake.ID, d.count)
	first := min(d.count, d.cap-d.head)
	copy(out[:first], d.ring[d.head:d.head+first])
	if first < d.count {
		copy(out[first:], d.ring[:d.count-first])
	}
	return out
}

// lastSeenTracker tracks the highest observed Discord message ID per monitored channel per guild
// so INVALID_SESSION fallback can issue a single bounded REST delta query (?after={last_seen}).
type lastSeenTracker struct {
	mu      sync.Mutex
	byGuild map[snowflake.ID]map[snowflake.ID]snowflake.ID
}

func newLastSeenTracker() *lastSeenTracker {
	return &lastSeenTracker{
		byGuild: make(map[snowflake.ID]map[snowflake.ID]snowflake.ID),
	}
}

func (t *lastSeenTracker) Record(guildID, channelID, messageID snowflake.ID) {
	if t == nil || guildID == 0 || channelID == 0 || messageID == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	gm := t.byGuild[guildID]
	if gm == nil {
		gm = make(map[snowflake.ID]snowflake.ID, 2)
		t.byGuild[guildID] = gm
	}
	if prev := gm[channelID]; messageID > prev {
		gm[channelID] = messageID
	}
}

func (t *lastSeenTracker) Seed(guildID snowflake.ID, channels map[snowflake.ID]snowflake.ID) {
	if t == nil || guildID == 0 || len(channels) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	gm := t.byGuild[guildID]
	if gm == nil {
		gm = make(map[snowflake.ID]snowflake.ID, len(channels))
		t.byGuild[guildID] = gm
	}
	for chID, msgID := range channels {
		if chID == 0 || msgID == 0 {
			continue
		}
		if prev := gm[chID]; msgID > prev {
			gm[chID] = msgID
		}
	}
}

func (t *lastSeenTracker) GuildSnapshot(guildID snowflake.ID) map[snowflake.ID]snowflake.ID {
	if t == nil || guildID == 0 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	gm := t.byGuild[guildID]
	if len(gm) == 0 {
		return nil
	}
	out := make(map[snowflake.ID]snowflake.ID, len(gm))
	for chID, msgID := range gm {
		out[chID] = msgID
	}
	return out
}

func (t *lastSeenTracker) DeleteGuild(guildID snowflake.ID) {
	if t == nil || guildID == 0 {
		return
	}
	t.mu.Lock()
	delete(t.byGuild, guildID)
	t.mu.Unlock()
}
