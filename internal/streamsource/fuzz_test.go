package streamsource

import (
	"testing"
	"time"

	"github.com/liria24/voicett/internal/session"
)

func FuzzParseTwitchChatMessage(f *testing.F) {
	f.Add([]byte(`{"chatter_user_id":"u1","chatter_user_name":"Alice","message_id":"m1","message":{"text":"hello PogChamp","fragments":[{"type":"text","text":"hello "},{"type":"emote","text":"PogChamp"}]},"badges":[{"set_id":"moderator"}]}`))
	f.Add([]byte(`{"chatter_user_id":"u2","message":{"text":"日本語テスト"},"cheer":{"bits":100}}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`not-json`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		msg, ok := ParseTwitchChatMessage("ws-1", session.StreamSessionKey("ws-1", "s-1"), raw, time.Unix(1700000000, 0).UTC())
		if !ok {
			return
		}
		for _, sp := range msg.EmoteSpans {
			if sp.Start < 0 || sp.End <= sp.Start || sp.End > len(msg.RawText) {
				t.Fatalf("invalid EmoteSpan [%d,%d) for RawText len %d", sp.Start, sp.End, len(msg.RawText))
			}
		}
	})
}
