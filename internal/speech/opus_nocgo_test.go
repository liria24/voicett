//go:build !cgo || noopus

package speech

import "testing"

func TestNoCGOOpusEncoderReturnsDescriptiveError(t *testing.T) {
	t.Parallel()
	enc := NewOpusEncoder()
	if enc == nil {
		t.Fatal("NewOpusEncoder returned nil")
	}
	if _, err := enc.EncodePCM48kMono(make([]byte, 1920)); err == nil {
		t.Fatal("expected error from noopOpusEncoder without CGO/libopus")
	}
}
