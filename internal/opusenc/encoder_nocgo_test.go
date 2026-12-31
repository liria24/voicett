//go:build !cgo || noopus

package opusenc

import (
	"errors"
	"testing"
)

func TestNoCGOEncoderStubReturnsErrUnsupported(t *testing.T) {
	t.Parallel()
	if enc, err := NewMonoVOIP(48000, 1, 64000); enc != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("NewMonoVOIP = (%v, %v), want (nil, ErrUnsupported)", enc, err)
	}
	var stub Encoder
	if err := stub.Reset(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Reset = %v, want ErrUnsupported", err)
	}
	if n, err := stub.EncodeInt16(nil, nil); n != 0 || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("EncodeInt16 = (%d, %v), want (0, ErrUnsupported)", n, err)
	}
	if stub.RawPtr() != nil {
		t.Fatal("expected nil RawPtr on stub encoder")
	}
	stub.Close()
}
