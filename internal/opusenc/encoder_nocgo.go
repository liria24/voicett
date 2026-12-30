//go:build !cgo || noopus

package opusenc

import "unsafe"

// Encoder is a no-op stub when CGO or libopus is disabled.
type Encoder struct{}

// NewMonoVOIP returns ErrUnsupported when built without libopus CGO support.
func NewMonoVOIP(_, _, _ int) (*Encoder, error) {
	return nil, ErrUnsupported
}

// Reset returns ErrUnsupported when built without libopus CGO support.
func (*Encoder) Reset() error {
	return ErrUnsupported
}

// EncodeInt16 returns ErrUnsupported when built without libopus CGO support.
func (*Encoder) EncodeInt16(_ []int16, _ []byte) (int, error) {
	return 0, ErrUnsupported
}

// RawPtr returns nil when built without libopus CGO support.
func (*Encoder) RawPtr() unsafe.Pointer {
	return nil
}

// Close is a no-op when built without libopus CGO support.
func (*Encoder) Close() {}
