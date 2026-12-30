//go:build cgo && !noopus

package opusenc

import (
	"bytes"
	"math"
	"testing"
)

func TestMonoVOIPEncoderLifecycleAndReset(t *testing.T) {
	enc, err := NewMonoVOIP(24000, DefaultBitrate, DefaultComplexity)
	if err != nil {
		t.Fatalf("NewMonoVOIP(24k): %v", err)
	}
	defer enc.Close()

	if enc.RawPtr() == nil {
		t.Fatal("expected non-nil RawPtr for open encoder")
	}

	silence := make([]int16, 480)
	tone := make([]int16, 480)
	for i := range tone {
		tone[i] = int16(10000 * math.Sin(2*math.Pi*440*float64(i)/24000))
	}

	var refBuf [MaxPacketBytes]byte
	refN, err := enc.EncodeInt16(silence, refBuf[:])
	if err != nil || refN == 0 {
		t.Fatalf("EncodeInt16(silence): n=%d err=%v", refN, err)
	}

	var toneBuf [MaxPacketBytes]byte
	if _, err := enc.EncodeInt16(tone, toneBuf[:]); err != nil {
		t.Fatalf("EncodeInt16(tone): %v", err)
	}
	if err := enc.Reset(); err != nil {
		t.Fatalf("Reset: %v", err)
	}

	var afterBuf [MaxPacketBytes]byte
	afterN, err := enc.EncodeInt16(silence, afterBuf[:])
	if err != nil {
		t.Fatalf("EncodeInt16(silence after reset): %v", err)
	}
	if !bytes.Equal(refBuf[:refN], afterBuf[:afterN]) {
		t.Fatalf("expected Reset() to match fresh encoder output (len %d vs %d)", refN, afterN)
	}

	enc.Close()
	enc.Close() // idempotent
	if enc.RawPtr() != nil {
		t.Fatal("expected nil RawPtr after Close")
	}
	if err := enc.Reset(); err == nil {
		t.Fatal("expected Reset error after Close")
	}
	if _, err := enc.EncodeInt16(silence, afterBuf[:]); err == nil {
		t.Fatal("expected EncodeInt16 error after Close")
	}
}

func TestMonoVOIPEncoderRejectsInvalidConfig(t *testing.T) {
	if _, err := NewMonoVOIP(12345, DefaultBitrate, DefaultComplexity); err == nil {
		t.Fatal("expected error for invalid sample rate")
	}
	if _, err := NewMonoVOIP(48000, DefaultBitrate, 99); err == nil {
		t.Fatal("expected error for invalid complexity")
	}
}
