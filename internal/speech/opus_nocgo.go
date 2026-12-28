//go:build !cgo || noopus

package speech

import "errors"

const maxOpusPacketBytes = 4000

// OpusEncoder encodes PCM audio into 4-byte little-endian length-prefixed
// raw Opus frames compatible with disgo voice.NewOpusReader.
type OpusEncoder interface {
	EncodePCM48kMono(pcm []byte) ([]byte, error)
}

type noopOpusEncoder struct{}

// NewOpusEncoder returns a fallback encoder when built without CGO/libopus.
func NewOpusEncoder() OpusEncoder {
	return &noopOpusEncoder{}
}

func (*noopOpusEncoder) EncodePCM48kMono(_ []byte) ([]byte, error) {
	return nil, errors.New("opus: built without CGO/libopus; rebuild with CGO_ENABLED=1 and libopus-dev")
}
