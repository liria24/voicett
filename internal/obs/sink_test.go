package obs

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/store"
)

type countingOpusStream struct {
	remaining int
	readCalls atomic.Int32
}

func (s *countingOpusStream) WaitPrebuffer(context.Context, int) error { return nil }
func (s *countingOpusStream) TryNextFrame() ([]byte, bool, error) {
	s.readCalls.Add(1)
	if s.remaining <= 0 {
		return nil, false, context.Canceled
	}
	s.remaining--
	return []byte{0xF8, 0xFF, 0xFE}, true, nil
}
func (s *countingOpusStream) BufferedFrames() int { return s.remaining }
func (s *countingOpusStream) UpstreamDone() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}
func (s *countingOpusStream) UpstreamErr() error                  { return nil }
func (s *countingOpusStream) TotalFrames() (int, bool)            { return s.remaining, true }
func (s *countingOpusStream) LastUpstreamProgressUnixNano() int64 { return time.Now().UnixNano() }
func (s *countingOpusStream) Close()                              {}

// Verify playOggFallback stops reading immediately once MaxOggOpusUtteranceFrames is reached
// instead of draining unbounded remaining frames, sends a valid Ogg binary frame, and completes on ACK.
func TestOBSSinkPlayOggFallbackStopsAtFrameCap(t *testing.T) {
	t.Parallel()
	token := "obs-ogg-cap-token-0123456789abcd"
	auth := &stubTokenAuth{
		byHash: map[string]*store.StreamSession{
			HashOBSToken(token): {SessionID: "sess_ogg_cap", WorkspaceID: "ws_ogg_cap"},
		},
	}
	hub := NewHub(HubConfig{Authenticator: auth, PingInterval: time.Second})
	srv := httptest.NewServer(hub)
	defer srv.Close()

	conn, _ := dialAndAuth(t, wsURL(srv), ClientMessage{
		Type:    "auth",
		Token:   token,
		Caps:    ClientCaps{WebCodecs: false},
		Visible: boolPtr(true),
	})
	defer func() { _ = conn.Close() }()

	var (
		gotOggFrame atomic.Bool
		gotEndFrame atomic.Bool
		gotEndCh    = make(chan struct{}, 1)
		readerDone  = make(chan struct{})
	)
	go func() {
		defer close(readerDone)
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.BinaryMessage && len(data) > 0 && data[0] == BinaryKindOggOpusUtterance {
				gotOggFrame.Store(true)
			}
			if mt == websocket.TextMessage {
				var msg struct {
					Type        string `json:"type"`
					Seq         uint64 `json:"seq"`
					TotalFrames int    `json:"total_frames"`
				}
				if err := json.Unmarshal(data, &msg); err == nil && msg.Type == "utterance_end" {
					if msg.TotalFrames == MaxOggOpusUtteranceFrames {
						gotEndFrame.Store(true)
					}
					_ = conn.WriteJSON(ClientMessage{Type: "ack", LastPlayedSeq: msg.Seq})
					select {
					case gotEndCh <- struct{}{}:
					default:
					}
				}
			}
		}
	}()

	sink := NewOBSSink(hub, "sess_ogg_cap")
	st := &countingOpusStream{remaining: MaxOggOpusUtteranceFrames + 500}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := sink.PlayStream(ctx, session.UtteranceMeta{UtteranceSeq: 1}, st); err != nil {
		t.Fatalf("PlayStream: %v", err)
	}
	select {
	case <-gotEndCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for utterance_end over OBS WebSocket")
	}
	_ = conn.Close()
	<-readerDone

	if !gotOggFrame.Load() {
		t.Fatal("expected binary Ogg Opus utterance frame (kind 0x02) to be sent to Ogg-only leader")
	}
	if !gotEndFrame.Load() {
		t.Fatalf("expected utterance_end with total_frames=%d", MaxOggOpusUtteranceFrames)
	}
	reads := int(st.readCalls.Load())
	if reads != MaxOggOpusUtteranceFrames+1 {
		t.Fatalf("expected playOggFallback to read exactly MaxOggOpusUtteranceFrames+1 (%d) frames, got %d", MaxOggOpusUtteranceFrames+1, reads)
	}
}
