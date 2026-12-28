//go:build cgo && !noopus

package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sync"
	"testing"
	"time"
)

func countLE32OpusFrames(t *testing.T, blob []byte) int {
	t.Helper()
	if err := validateLE32OpusStream(blob); err != nil {
		t.Fatalf("invalid LE32 opus stream: %v", err)
	}
	offset := 0
	frames := 0
	for offset < len(blob) {
		pktLen := int(binary.LittleEndian.Uint32(blob[offset : offset+4]))
		offset += 4 + pktLen
		frames++
	}
	return frames
}

func TestCGOOpusEncoderPoolReuseResetAndClose(t *testing.T) {
	enc := NewOpusEncoder().(*cgoOpusEncoder)
	defer func() { _ = enc.Close() }()

	// Build 2x 20ms mono 48kHz PCM frames (one loud tone-like square wave, one silence).
	frameBytes := opusFrameSamplesPerChannel * opusMonoChannels * 2
	loud := make([]byte, frameBytes*2)
	for i := 0; i+1 < len(loud); i += 2 {
		v := int16(8000)
		if (i/64)%2 == 0 {
			v = -8000
		}
		binary.LittleEndian.PutUint16(loud[i:i+2], uint16(v))
	}
	silence := make([]byte, frameBytes*2)

	// Encode silence on a fresh encoder as reference.
	refSilence, err := enc.EncodePCM48kMono(silence)
	if err != nil || len(refSilence) == 0 {
		t.Fatalf("reference silence encode failed: %v", err)
	}
	if len(enc.monoPool) != 1 {
		t.Fatalf("expected 1 pooled mono encoder after encode, got %d", len(enc.monoPool))
	}

	// Dirty the pooled encoder with loud PCM, then encode silence again -> OPUS_RESET_STATE must match fresh encoder output.
	if _, err := enc.EncodePCM48kMono(loud); err != nil {
		t.Fatalf("loud encode failed: %v", err)
	}
	afterReset, err := enc.EncodePCM48kMono(silence)
	if err != nil {
		t.Fatalf("silence after reset failed: %v", err)
	}
	if !bytes.Equal(refSilence, afterReset) {
		t.Fatalf("expected OPUS_RESET_STATE to match fresh encoder output (len %d vs %d)", len(refSilence), len(afterReset))
	}
	if len(enc.monoPool) != 1 {
		t.Fatalf("expected pooled mono encoder reused (pool len 1), got %d", len(enc.monoPool))
	}

	if err := enc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(enc.monoPool) != 0 || len(enc.stereoPool) != 0 || len(enc.mono24kPool) != 0 {
		t.Fatalf("expected empty pools after Close, got mono=%d stereo=%d mono24k=%d",
			len(enc.monoPool), len(enc.stereoPool), len(enc.mono24kPool))
	}
}

func TestCGOOpusEncoder24kFloatBatchComplexitySignalAndClose(t *testing.T) {
	enc := NewOpusEncoder().(*cgoOpusEncoder)
	defer func() { _ = enc.Close() }()

	// Verify OPUS_SET_COMPLEXITY(defaultOpusComplexity) and OPUS_SET_SIGNAL(OPUS_SIGNAL_VOICE) across all 3 encoder pools.
	if _, err := enc.EncodePCM48kMono(make([]byte, opusFrameSamplesPerChannel*2)); err != nil {
		t.Fatalf("warm 48k mono: %v", err)
	}
	if _, err := enc.EncodePCM48kStereo(make([]byte, opusFrameSamplesPerChannel*2*2)); err != nil {
		t.Fatalf("warm 48k stereo: %v", err)
	}
	if _, err := enc.EncodeFloat32_24kMono(make([]float32, opusFrameSamples24k), 1.0); err != nil {
		t.Fatalf("warm 24k mono: %v", err)
	}

	for _, pool := range []struct {
		name string
		ch   int
		rate int
	}{
		{"48k mono", opusMonoChannels, ExpectedSampleRate},
		{"48k stereo", opusStereoChannels, ExpectedSampleRate},
		{"24k mono", opusMonoChannels, chibiOpusSampleRate},
	} {
		p := enc.poolFor(pool.rate, pool.ch)
		rawEnc := <-p
		comp, err := opusEncoderComplexity(rawEnc)
		if err != nil || comp != defaultOpusComplexity {
			p <- rawEnc
			t.Fatalf("%s complexity = %d err=%v, want %d", pool.name, comp, err, defaultOpusComplexity)
		}
		sig, err := opusEncoderSignal(rawEnc)
		if err != nil || sig != opusSignalVoice {
			p <- rawEnc
			t.Fatalf("%s signal = %d err=%v, want %d", pool.name, sig, err, opusSignalVoice)
		}
		p <- rawEnc
	}

	// Encode >2.2s audio (110 full frames + 123 tail samples = 111 frames) -> forces >1 batch call.
	totalSamples := 110*opusFrameSamples24k + 123
	wave := make([]float32, totalSamples)
	for i := range wave {
		wave[i] = float32(0.4 * math.Sin(2*math.Pi*440*float64(i)/float64(chibiOpusSampleRate)))
	}
	blob, err := enc.EncodeFloat32_24kMono(wave, 1.0)
	if err != nil {
		t.Fatalf("EncodeFloat32_24kMono multi-batch failed: %v", err)
	}
	if gotFrames := countLE32OpusFrames(t, blob); gotFrames != 111 {
		t.Fatalf("expected 111 frames, got %d", gotFrames)
	}

	// Clamping + NaN + zero/negative/NaN gain handling.
	hot := []float32{2.5, -2.5, float32(math.NaN()), 0.5}
	hotBlob, err := enc.EncodeFloat32_24kMono(hot, 1.0)
	if err != nil {
		t.Fatalf("EncodeFloat32_24kMono hot clamp failed: %v", err)
	}
	if gotFrames := countLE32OpusFrames(t, hotBlob); gotFrames != 1 {
		t.Fatalf("expected 1 frame for hot clamp, got %d", gotFrames)
	}

	silence := make([]float32, opusFrameSamples24k*2)
	refZero, err := enc.EncodeFloat32_24kMono(silence, 1.0)
	if err != nil {
		t.Fatalf("refZero failed: %v", err)
	}
	for _, g := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		got, err := enc.EncodeFloat32_24kMono(wave[:opusFrameSamples24k*2], g)
		if err != nil {
			t.Fatalf("EncodeFloat32_24kMono gain=%v failed: %v", g, err)
		}
		if !bytes.Equal(refZero, got) {
			t.Fatalf("expected gain=%v to encode identically to silence (len %d vs %d)", g, len(got), len(refZero))
		}
	}

	// Pool reuse + OPUS_RESET_STATE determinism.
	if len(enc.mono24kPool) != 1 {
		t.Fatalf("expected 1 pooled 24k mono encoder, got %d", len(enc.mono24kPool))
	}
	if _, err := enc.EncodeFloat32_24kMono(wave[:opusFrameSamples24k*2], 1.0); err != nil {
		t.Fatalf("dirty 24k encoder: %v", err)
	}
	afterReset, err := enc.EncodeFloat32_24kMono(silence, 1.0)
	if err != nil {
		t.Fatalf("silence after reset 24k failed: %v", err)
	}
	if !bytes.Equal(refZero, afterReset) {
		t.Fatalf("expected 24k OPUS_RESET_STATE to match fresh silence output")
	}

	if err := enc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(enc.monoPool) != 0 || len(enc.stereoPool) != 0 || len(enc.mono24kPool) != 0 || len(enc.dec24kPool) != 0 {
		t.Fatalf("expected all pools empty after Close, got mono=%d stereo=%d mono24k=%d dec24k=%d",
			len(enc.monoPool), len(enc.stereoPool), len(enc.mono24kPool), len(enc.dec24kPool))
	}
}

func TestCGOOpusRescale24kMono(t *testing.T) {
	enc := NewOpusEncoder().(*cgoOpusEncoder)
	defer func() { _ = enc.Close() }()

	if _, ok := any(enc).(OpusRescaler); !ok {
		t.Fatal("expected *cgoOpusEncoder to implement OpusRescaler")
	}

	// Build a 10-frame (200ms) 24kHz mono 440Hz sine wave at 0.4 amplitude.
	totalSamples := 10 * opusFrameSamples24k
	wave := make([]float32, totalSamples)
	for i := range wave {
		wave[i] = float32(0.4 * math.Sin(2*math.Pi*440*float64(i)/float64(chibiOpusSampleRate)))
	}
	baseBlob, err := enc.EncodeFloat32_24kMono(wave, 1.0)
	if err != nil {
		t.Fatalf("EncodeFloat32_24kMono: %v", err)
	}
	baseFrames := countLE32OpusFrames(t, baseBlob)
	if baseFrames != 10 {
		t.Fatalf("expected 10 base frames, got %d", baseFrames)
	}

	// Unity gain fast path returns exact identical bytes without allocating decoder.
	sameBlob, err := enc.RescaleOpus24kMono(baseBlob, 1.0)
	if err != nil || !bytes.Equal(sameBlob, baseBlob) {
		t.Fatalf("expected unity gain fast path identical bytes, err=%v", err)
	}

	// Half gain & 1.5x gain preserve frame count and decode cleanly.
	halfBlob, err := enc.RescaleOpus24kMono(baseBlob, 0.5)
	if err != nil {
		t.Fatalf("RescaleOpus24kMono(0.5): %v", err)
	}
	if got := countLE32OpusFrames(t, halfBlob); got != baseFrames {
		t.Fatalf("half gain frame count = %d, want %d", got, baseFrames)
	}
	if bytes.Equal(halfBlob, baseBlob) {
		t.Fatal("expected 0.5x rescaled opus stream to differ from base stream")
	}

	boostBlob, err := enc.RescaleOpus24kMono(baseBlob, 1.5)
	if err != nil {
		t.Fatalf("RescaleOpus24kMono(1.5): %v", err)
	}
	if got := countLE32OpusFrames(t, boostBlob); got != baseFrames {
		t.Fatalf("1.5x gain frame count = %d, want %d", got, baseFrames)
	}

	zeroBlob, err := enc.RescaleOpus24kMono(baseBlob, 0)
	if err != nil {
		t.Fatalf("RescaleOpus24kMono(0): %v", err)
	}
	if got := countLE32OpusFrames(t, zeroBlob); got != baseFrames {
		t.Fatalf("zero gain frame count = %d, want %d", got, baseFrames)
	}

	if len(enc.dec24kPool) != 1 || len(enc.mono24kPool) != 1 {
		t.Fatalf("expected pooled decoder & 24k encoder reused (len 1 each), got dec=%d enc=%d",
			len(enc.dec24kPool), len(enc.mono24kPool))
	}

	if err := enc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(enc.dec24kPool) != 0 || len(enc.mono24kPool) != 0 {
		t.Fatalf("expected pools drained after Close, got dec=%d enc=%d", len(enc.dec24kPool), len(enc.mono24kPool))
	}
}

func TestCGOOpusRescale48kMonoAndDrainIdle(t *testing.T) {
	enc := NewOpusEncoder().(*cgoOpusEncoder)
	defer func() { _ = enc.Close() }()

	if _, ok := any(enc).(OpusRescaler48k); !ok {
		t.Fatal("expected *cgoOpusEncoder to implement OpusRescaler48k")
	}
	if _, ok := any(enc).(IdleDrainable); !ok {
		t.Fatal("expected *cgoOpusEncoder to implement IdleDrainable")
	}

	// Build a 6-frame (120ms) 48kHz mono 440Hz sine wave PCM16LE.
	totalSamples := 6 * opusFrameSamplesPerChannel
	pcm := make([]byte, totalSamples*2)
	for i := 0; i < totalSamples; i++ {
		s := int16(12000 * math.Sin(2*math.Pi*440*float64(i)/float64(ExpectedSampleRate)))
		binary.LittleEndian.PutUint16(pcm[i*2:i*2+2], uint16(s))
	}
	baseBlob, err := enc.EncodePCM48kMono(pcm)
	if err != nil {
		t.Fatalf("EncodePCM48kMono: %v", err)
	}
	if got := countLE32OpusFrames(t, baseBlob); got != 6 {
		t.Fatalf("expected 6 frames, got %d", got)
	}

	halfBlob, err := enc.RescaleOpus48kMono(baseBlob, 0.5)
	if err != nil {
		t.Fatalf("RescaleOpus48kMono(0.5): %v", err)
	}
	if got := countLE32OpusFrames(t, halfBlob); got != 6 {
		t.Fatalf("expected 6 rescaled 48k frames, got %d", got)
	}
	if bytes.Equal(halfBlob, baseBlob) {
		t.Fatal("expected 0.5x rescaled 48k stream to differ from base")
	}
	if len(enc.dec48kPool) != 1 || len(enc.monoPool) != 1 {
		t.Fatalf("expected pooled 48k decoder & mono encoder, got dec48=%d mono=%d", len(enc.dec48kPool), len(enc.monoPool))
	}

	// DrainIdle destroys idle pooled instances WITHOUT closing the pool for future reuse.
	enc.DrainIdle()
	if len(enc.monoPool) != 0 || len(enc.stereoPool) != 0 || len(enc.mono24kPool) != 0 || len(enc.dec24kPool) != 0 || len(enc.dec48kPool) != 0 {
		t.Fatalf("expected all pools empty after DrainIdle")
	}
	if _, err := enc.RescaleOpus48kMono(baseBlob, 0.75); err != nil {
		t.Fatalf("RescaleOpus48kMono after DrainIdle must repopulate pool cleanly: %v", err)
	}
	if len(enc.dec48kPool) != 1 || len(enc.monoPool) != 1 {
		t.Fatalf("expected pools repopulated after DrainIdle, got dec48=%d mono=%d", len(enc.dec48kPool), len(enc.monoPool))
	}
}

func TestCGOOpusOutputCapacityTrimmedAndHugeGainClamped(t *testing.T) {
	enc := NewOpusEncoder().(*cgoOpusEncoder)
	defer func() { _ = enc.Close() }()

	// 10s of 24kHz mono audio (500 frames) verifies trimmed capacity (PIPE-19).
	totalSamples := 500 * opusFrameSamples24k
	wave := make([]float32, totalSamples)
	for i := range wave {
		wave[i] = float32(0.25 * math.Sin(2*math.Pi*440*float64(i)/float64(chibiOpusSampleRate)))
	}
	blob, err := enc.EncodeFloat32_24kMono(wave, 1.0)
	if err != nil {
		t.Fatalf("EncodeFloat32_24kMono: %v", err)
	}
	if cap(blob) > len(blob)*3/2 && cap(blob)-len(blob) > 4096 {
		t.Fatalf("expected trimmed opus capacity, got len=%d cap=%d", len(blob), cap(blob))
	}

	// Huge finite gainRatio must clamp cleanly without int64 overflow (PIPE-13).
	rescaledFull, err := enc.RescaleOpus24kMono(blob, 1e30)
	if err != nil {
		t.Fatalf("RescaleOpus24kMono huge finite gain failed: %v", err)
	}
	if got := countLE32OpusFrames(t, rescaledFull); got != 500 {
		t.Fatalf("expected 500 frames after huge gain rescale, got %d", got)
	}
	if cap(rescaledFull) > len(rescaledFull)*3/2 && cap(rescaledFull)-len(rescaledFull) > 4096 {
		t.Fatalf("expected trimmed rescaled opus capacity, got len=%d cap=%d", len(rescaledFull), cap(rescaledFull))
	}
}

func runFrameRescalerOverLE32(t *testing.T, fr OpusFrameRescaler, blob []byte) []byte {
	t.Helper()
	var out []byte
	var lenBuf [4]byte
	for pos := 0; pos < len(blob); {
		pktLen := int(binary.LittleEndian.Uint32(blob[pos : pos+4]))
		pos += 4
		pkts, err := fr.RescaleFrame(blob[pos : pos+pktLen])
		if err != nil {
			t.Fatalf("RescaleFrame: %v", err)
		}
		for _, p := range pkts {
			binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(p)))
			out = append(out, lenBuf[:]...)
			out = append(out, p...)
		}
		pos += pktLen
	}
	if last, err := fr.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	} else if len(last) > 0 {
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(last)))
		out = append(out, lenBuf[:]...)
		out = append(out, last...)
	}
	return out
}

func TestCGOStreamingOpusFrameRescalerParityAndLifecycle(t *testing.T) {
	enc := NewOpusEncoder().(*cgoOpusEncoder)
	defer func() { _ = enc.Close() }()

	if _, ok := any(enc).(StreamingOpusRescaler); !ok {
		t.Fatal("expected *cgoOpusEncoder to implement StreamingOpusRescaler")
	}
	if _, ok := any(enc).(StreamingOpusRescaler48k); !ok {
		t.Fatal("expected *cgoOpusEncoder to implement StreamingOpusRescaler48k")
	}

	// Reject invalid gains.
	for _, bad := range []float64{-0.1, math.NaN(), math.Inf(1)} {
		if _, err := enc.NewFrameRescaler24kMono(bad); err == nil {
			t.Fatalf("expected error for invalid 24k gain %v", bad)
		}
		if _, err := enc.NewFrameRescaler48kMono(bad); err == nil {
			t.Fatalf("expected error for invalid 48k gain %v", bad)
		}
	}

	// 1. 24 kHz mono exact bit-for-bit parity against RescaleOpus24kMono.
	wave24 := make([]float32, 10*opusFrameSamples24k)
	for i := range wave24 {
		wave24[i] = float32(0.4 * math.Sin(2*math.Pi*440*float64(i)/float64(chibiOpusSampleRate)))
	}
	blob24, err := enc.EncodeFloat32_24kMono(wave24, 1.0)
	if err != nil {
		t.Fatalf("EncodeFloat32_24kMono: %v", err)
	}
	for _, gain := range []float64{0.0, 0.5, 1.0, 1.5} {
		want, err := enc.RescaleOpus24kMono(blob24, gain)
		if err != nil {
			t.Fatalf("batch 24k gain=%v: %v", gain, err)
		}
		fr, err := enc.NewFrameRescaler24kMono(gain)
		if err != nil {
			t.Fatalf("NewFrameRescaler24kMono(%v): %v", gain, err)
		}
		got := runFrameRescalerOverLE32(t, fr, blob24)
		fr.Close()
		fr.Close() // idempotent
		if !bytes.Equal(got, want) {
			t.Fatalf("24k streaming vs batch mismatch for gain=%v: got=%dB want=%dB", gain, len(got), len(want))
		}
	}

	// 2. 48 kHz mono exact bit-for-bit parity against RescaleOpus48kMono.
	pcm48 := make([]byte, 6*opusFrameSamplesPerChannel*2)
	for i := 0; i < 6*opusFrameSamplesPerChannel; i++ {
		s := int16(12000 * math.Sin(2*math.Pi*440*float64(i)/float64(ExpectedSampleRate)))
		binary.LittleEndian.PutUint16(pcm48[i*2:], uint16(s))
	}
	blob48, err := enc.EncodePCM48kMono(pcm48)
	if err != nil {
		t.Fatalf("EncodePCM48kMono: %v", err)
	}
	for _, gain := range []float64{0.0, 0.75, 1.0, 1.4} {
		want, err := enc.RescaleOpus48kMono(blob48, gain)
		if err != nil {
			t.Fatalf("batch 48k gain=%v: %v", gain, err)
		}
		fr, err := enc.NewFrameRescaler48kMono(gain)
		if err != nil {
			t.Fatalf("NewFrameRescaler48kMono(%v): %v", gain, err)
		}
		got := runFrameRescalerOverLE32(t, fr, blob48)
		fr.Close()
		if !bytes.Equal(got, want) {
			t.Fatalf("48k streaming vs batch mismatch for gain=%v: got=%dB want=%dB", gain, len(got), len(want))
		}
	}

	// 3. Multi-duration packets (10ms + 40ms + 60ms + trailing 10ms) exercise accBuf accumulation,
	// multi-frame output (len(outPkts) > 1), and non-empty flush_opus_mono_acc with bit-for-bit parity.
	makeSinePCM16 := func(sr, n int) []int16 {
		pcm := make([]int16, n)
		for i := range pcm {
			pcm[i] = int16(10000 * math.Sin(2*math.Pi*440*float64(i)/float64(sr)))
		}
		return pcm
	}
	var mixed24 []byte
	for _, durSamples := range []int{240, 960, 1440, 240} { // 10ms, 40ms, 60ms, 10ms -> total 120ms + flush check
		part, pErr := enc.encodePCMMonoPacketWithFrameSamples(chibiOpusSampleRate, durSamples, makeSinePCM16(chibiOpusSampleRate, durSamples))
		if pErr != nil {
			t.Fatalf("encode 24k dur=%d: %v", durSamples, pErr)
		}
		mixed24 = append(mixed24, part...)
	}
	// Add one final trailing 10ms packet so total = 130ms (6 full 20ms frames + 10ms acc flushed!).
	tail10, err := enc.encodePCMMonoPacketWithFrameSamples(chibiOpusSampleRate, 240, makeSinePCM16(chibiOpusSampleRate, 240))
	if err != nil {
		t.Fatalf("encode 24k tail10: %v", err)
	}
	mixed24 = append(mixed24, tail10...)

	wantMixed, err := enc.RescaleOpus24kMono(mixed24, 0.65)
	if err != nil {
		t.Fatalf("batch RescaleOpus24kMono(mixed24): %v", err)
	}
	frMixed, err := enc.NewFrameRescaler24kMono(0.65)
	if err != nil {
		t.Fatalf("NewFrameRescaler24kMono(0.65): %v", err)
	}
	var sawZeroOut, sawMultiOut, sawFlushOut bool
	var gotMixed []byte
	var lenBuf [4]byte
	for pos := 0; pos < len(mixed24); {
		pLen := int(binary.LittleEndian.Uint32(mixed24[pos : pos+4]))
		pos += 4
		pkts, rErr := frMixed.RescaleFrame(mixed24[pos : pos+pLen])
		if rErr != nil {
			t.Fatalf("RescaleFrame(mixed24): %v", rErr)
		}
		if len(pkts) == 0 {
			sawZeroOut = true
		}
		if len(pkts) > 1 {
			sawMultiOut = true
		}
		for _, p := range pkts {
			binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(p)))
			gotMixed = append(gotMixed, lenBuf[:]...)
			gotMixed = append(gotMixed, p...)
		}
		pos += pLen
	}
	if last, fErr := frMixed.Flush(); fErr != nil {
		t.Fatalf("Flush(mixed24): %v", fErr)
	} else if len(last) > 0 {
		sawFlushOut = true
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(last)))
		gotMixed = append(gotMixed, lenBuf[:]...)
		gotMixed = append(gotMixed, last...)
	}
	frMixed.Close()
	if !sawZeroOut || !sawMultiOut || !sawFlushOut {
		t.Fatalf("expected accBuf 0-out, multi-out, and Flush exercised: zero=%v multi=%v flush=%v", sawZeroOut, sawMultiOut, sawFlushOut)
	}
	if !bytes.Equal(gotMixed, wantMixed) {
		t.Fatalf("mixed-duration 24k streaming vs batch mismatch: got=%dB want=%dB", len(gotMixed), len(wantMixed))
	}

	// 4. Invalid inputs, corrupt Opus payload, huge gain clamp, -Inf rejection, and closed error semantics.
	if _, err := enc.NewFrameRescaler24kMono(math.Inf(-1)); err == nil {
		t.Fatal("expected error for -Inf gain")
	}
	frHuge, err := enc.NewFrameRescaler24kMono(1e30)
	if err != nil {
		t.Fatalf("NewFrameRescaler24kMono(1e30): %v", err)
	}
	if gotHuge := runFrameRescalerOverLE32(t, frHuge, blob24); countLE32OpusFrames(t, gotHuge) != 10 {
		t.Fatalf("expected 10 frames after huge gain clamp, got %d", countLE32OpusFrames(t, gotHuge))
	}
	frHuge.Close()

	frErrCheck, err := enc.NewFrameRescaler24kMono(0.75)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := frErrCheck.RescaleFrame(nil); err == nil {
		t.Fatal("expected error for empty packet")
	}
	if _, err := frErrCheck.RescaleFrame(make([]byte, maxOpusPacketBytes+1)); err == nil {
		t.Fatal("expected error for oversized packet")
	}
	if _, err := frErrCheck.RescaleFrame([]byte{0xFF, 0xFF, 0xFF}); err == nil {
		t.Fatal("expected opus_decode error for corrupt Opus packet")
	}
	frErrCheck.Close()
	if _, err := frErrCheck.RescaleFrame([]byte{0x01, 0x02}); err != errOpusFrameRescalerClosed {
		t.Fatalf("expected errOpusFrameRescalerClosed after Close, got %v", err)
	}
	if last, err := frErrCheck.Flush(); err != nil || last != nil {
		t.Fatalf("expected nil, nil from Flush after Close, got len=%d err=%v", len(last), err)
	}

	// 5. Concurrent RescaleFrame + Flush + Close race safety (no C UAF under -race).
	pktLen := int(binary.LittleEndian.Uint32(blob24[:4]))
	samplePkt := append([]byte(nil), blob24[4:4+pktLen]...)
	for range 16 {
		fr, err := enc.NewFrameRescaler24kMono(0.75)
		if err != nil {
			t.Fatalf("NewFrameRescaler24kMono race: %v", err)
		}
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			for range 10 {
				if _, rErr := fr.RescaleFrame(samplePkt); rErr != nil {
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			_, _ = fr.Flush()
		}()
		go func() {
			defer wg.Done()
			fr.Close()
		}()
		wg.Wait()
		fr.Close()
	}

	// 6. Pooled instances are reused, drained cleanly, and closing owner while a rescaler is open is safe.
	if len(enc.dec24kPool) != 1 || len(enc.mono24kPool) != 1 {
		t.Fatalf("expected 1 pooled 24k dec/enc, got dec=%d enc=%d", len(enc.dec24kPool), len(enc.mono24kPool))
	}
	if len(enc.dec48kPool) != 1 || len(enc.monoPool) != 1 {
		t.Fatalf("expected 1 pooled 48k dec/enc, got dec=%d enc=%d", len(enc.dec48kPool), len(enc.monoPool))
	}
	enc.DrainIdle()
	if len(enc.dec24kPool) != 0 || len(enc.mono24kPool) != 0 || len(enc.dec48kPool) != 0 || len(enc.monoPool) != 0 {
		t.Fatalf("expected all pools empty after DrainIdle")
	}

	enc2 := NewOpusEncoder().(*cgoOpusEncoder)
	openFR, err := enc2.NewFrameRescaler24kMono(0.5)
	if err != nil {
		t.Fatalf("enc2.NewFrameRescaler24kMono: %v", err)
	}
	if err := enc2.Close(); err != nil {
		t.Fatalf("enc2.Close while rescaler open: %v", err)
	}
	// Open rescaler can still finish and cleanly destroy its C handles on Close without returning to closed pool.
	if _, err := openFR.RescaleFrame(samplePkt); err != nil {
		t.Fatalf("openFR.RescaleFrame after owner Close: %v", err)
	}
	openFR.Close()
	if len(enc2.dec24kPool) != 0 || len(enc2.mono24kPool) != 0 {
		t.Fatalf("expected closed owner pools to remain empty, got dec=%d enc=%d", len(enc2.dec24kPool), len(enc2.mono24kPool))
	}
}

func TestF3_StreamingRescaleBatchParityAndZeroAllocHotPath(t *testing.T) {
	enc := NewOpusEncoder().(*cgoOpusEncoder)
	defer func() { _ = enc.Close() }()

	// Synthesize 60 frames (1.2s) of 24kHz mono Opus sine audio.
	const totalFrames = 60
	samples := make([]float32, totalFrames*opusFrameSamples24k)
	for i := range samples {
		samples[i] = 0.5 * float32(math.Sin(2*math.Pi*440*float64(i)/float64(chibiOpusSampleRate)))
	}
	blob24, err := enc.EncodeFloat32_24kMono(samples, 1.0)
	if err != nil {
		t.Fatalf("EncodeFloat32_24kMono: %v", err)
	}

	want, err := enc.RescaleOpus24kMono(blob24, 0.75)
	if err != nil {
		t.Fatalf("RescaleOpus24kMono: %v", err)
	}

	// 1. Cached readyOpusStream via WaitPrebuffer -> single-shot batch CGO -> bit-for-bit parity + 0 alloc TryNextFrame.
	fr, err := enc.NewFrameRescaler24kMono(0.75)
	if err != nil {
		t.Fatalf("NewFrameRescaler24kMono: %v", err)
	}
	rs := newStreamingRescaleStream(context.Background(), newReadyOpusStream(blob24, time.Now()), fr, nil)
	if err := rs.WaitPrebuffer(context.Background(), 24); err != nil {
		t.Fatalf("WaitPrebuffer: %v", err)
	}
	if gotBuf := rs.BufferedFrames(); gotBuf != totalFrames {
		t.Fatalf("expected BufferedFrames() == %d after single-shot WaitPrebuffer, got %d", totalFrames, gotBuf)
	}

	var got []byte
	var hdr [4]byte
	for {
		pkt, ok, tErr := rs.TryNextFrame()
		if ok {
			binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
			got = append(got, hdr[:]...)
			got = append(got, pkt...)
			continue
		}
		if errors.Is(tErr, io.EOF) {
			break
		}
		t.Fatalf("unexpected TryNextFrame result: ok=%v err=%v", ok, tErr)
	}
	rs.Close()
	if !bytes.Equal(got, want) {
		t.Fatalf("F3-v2 batch streamingRescaleStream mismatch vs RescaleOpus24kMono: got=%dB want=%dB", len(got), len(want))
	}

	// 2. Verify 20ms hot-path TryNextFrame() performs strictly 0 allocations.
	frHot, err := enc.NewFrameRescaler24kMono(0.75)
	if err != nil {
		t.Fatalf("NewFrameRescaler24kMono(hot): %v", err)
	}
	rsHot := newStreamingRescaleStream(context.Background(), newReadyOpusStream(blob24, time.Now()), frHot, nil)
	if err := rsHot.WaitPrebuffer(context.Background(), 24); err != nil {
		t.Fatalf("WaitPrebuffer(hot): %v", err)
	}
	allocs := testing.AllocsPerRun(totalFrames, func() {
		_, _, _ = rsHot.TryNextFrame()
	})
	rsHot.Close()
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/op on streamingRescaleStream.TryNextFrame() hot path, got %.2f", allocs)
	}

	// 3. Multi-slice live streamFlight reader -> background pump produces exact bit-for-bit parity.
	now := time.Now()
	flight := newStreamFlight(context.Background(), func() {}, 40, now, time.Now)
	router := NewRouter(nil, nil, nil)
	rd := newFlightStreamReader(router, context.Background(), "f3-test", flight, false, "", ProviderVoicevox, now)
	frLive, err := enc.NewFrameRescaler24kMono(0.75)
	if err != nil {
		t.Fatalf("NewFrameRescaler24kMono(live): %v", err)
	}
	rsLive := newStreamingRescaleStream(context.Background(), rd, frLive, nil)

	// Extract packets from blob24 and push in 2 slices (25 + 35).
	var pkts [][]byte
	for pos := 0; pos < len(blob24); {
		pLen := int(binary.LittleEndian.Uint32(blob24[pos : pos+4]))
		pos += 4
		pkts = append(pkts, blob24[pos:pos+pLen])
		pos += pLen
	}
	for _, pkt := range pkts[:25] {
		if err := flight.appendFrame(pkt); err != nil {
			t.Fatalf("appendFrame slice0: %v", err)
		}
	}
	if err := rsLive.WaitPrebuffer(context.Background(), 24); err != nil {
		t.Fatalf("WaitPrebuffer(live): %v", err)
	}

	go func() {
		time.Sleep(15 * time.Millisecond)
		for _, pkt := range pkts[25:] {
			_ = flight.appendFrame(pkt)
		}
		flight.finalizeBuffer(nil)
		flight.markDone(nil)
	}()

	var gotLive []byte
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pkt, ok, tErr := rsLive.TryNextFrame()
		if ok {
			binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
			gotLive = append(gotLive, hdr[:]...)
			gotLive = append(gotLive, pkt...)
			continue
		}
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			t.Fatalf("rsLive.TryNextFrame err: %v", tErr)
		}
		time.Sleep(2 * time.Millisecond)
	}
	rsLive.Close()
	if !bytes.Equal(gotLive, want) {
		t.Fatalf("F3-v2 live multi-slice streamingRescaleStream mismatch: got=%dB want=%dB", len(gotLive), len(want))
	}
}

func BenchmarkStreamingRescale(b *testing.B) {
	enc := NewOpusEncoder().(*cgoOpusEncoder)
	defer func() { _ = enc.Close() }()

	const totalFrames = 100
	samples := make([]float32, totalFrames*opusFrameSamples24k)
	for i := range samples {
		samples[i] = 0.5 * float32(math.Sin(2*math.Pi*440*float64(i)/float64(chibiOpusSampleRate)))
	}
	blob24, err := enc.EncodeFloat32_24kMono(samples, 1.0)
	if err != nil {
		b.Fatalf("EncodeFloat32_24kMono: %v", err)
	}

	b.Run("Batch100Frames", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			fr, rErr := enc.NewFrameRescaler24kMono(0.75)
			if rErr != nil {
				b.Fatal(rErr)
			}
			rs := newStreamingRescaleStream(context.Background(), newReadyOpusStream(blob24, time.Now()), fr, nil)
			if wErr := rs.WaitPrebuffer(context.Background(), 24); wErr != nil {
				b.Fatal(wErr)
			}
			for {
				_, ok, tErr := rs.TryNextFrame()
				if !ok {
					if errors.Is(tErr, io.EOF) {
						break
					}
					b.Fatalf("TryNextFrame: %v", tErr)
				}
			}
			rs.Close()
		}
	})

	b.Run("TryNextFrameHotPath", func(b *testing.B) {
		fr, rErr := enc.NewFrameRescaler24kMono(0.75)
		if rErr != nil {
			b.Fatal(rErr)
		}
		rs := newStreamingRescaleStream(context.Background(), newReadyOpusStream(blob24, time.Now()), fr, nil)
		if wErr := rs.WaitPrebuffer(context.Background(), 24); wErr != nil {
			b.Fatal(wErr)
		}
		defer rs.Close()

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, ok, _ := rs.TryNextFrame()
			if !ok {
				rs.mu.Lock()
				rs.outOffset = 0
				rs.mu.Unlock()
			}
		}
	})
}
