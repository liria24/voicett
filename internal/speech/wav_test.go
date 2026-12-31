package speech

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

func buildTestWAV(format uint16, channels uint16, sampleRate uint32, bits uint16, extraChunks [][2]string, dataSizeOverride *uint32, pcm []byte) []byte {
	var body bytes.Buffer
	// Optional extra chunks (e.g. odd-length JUNK chunk to verify RIFF 2-byte alignment padding).
	for _, kv := range extraChunks {
		body.WriteString(kv[0])
		_ = binary.Write(&body, binary.LittleEndian, uint32(len(kv[1])))
		body.WriteString(kv[1])
		if len(kv[1])%2 == 1 {
			body.WriteByte(0)
		}
	}
	body.WriteString("fmt ")
	_ = binary.Write(&body, binary.LittleEndian, uint32(16))
	_ = binary.Write(&body, binary.LittleEndian, format)
	_ = binary.Write(&body, binary.LittleEndian, channels)
	_ = binary.Write(&body, binary.LittleEndian, sampleRate)
	byteRate := sampleRate * uint32(channels) * uint32(bits/8)
	blockAlign := channels * (bits / 8)
	_ = binary.Write(&body, binary.LittleEndian, byteRate)
	_ = binary.Write(&body, binary.LittleEndian, blockAlign)
	_ = binary.Write(&body, binary.LittleEndian, bits)

	body.WriteString("data")
	sz := uint32(len(pcm))
	if dataSizeOverride != nil {
		sz = *dataSizeOverride
	}
	_ = binary.Write(&body, binary.LittleEndian, sz)
	body.Write(pcm)

	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(4+body.Len()))
	out.WriteString("WAVE")
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestParsePCM48kMonoWAVEdgeCasesAndClamp(t *testing.T) {
	t.Parallel()
	wantPCM := []byte{0x10, 0x00, 0xF0, 0xFF, 0x20, 0x01}

	// 1. Valid WAV with odd-length JUNK chunk padding.
	wavPad := buildTestWAV(1, 1, 48000, 16, [][2]string{{"JUNK", "odd"}}, nil, wantPCM)
	got, err := ParsePCM48kMonoWAV(wavPad)
	if err != nil || !bytes.Equal(got, wantPCM) {
		t.Fatalf("odd-padded WAV: got %x err=%v, want %x", got, err, wantPCM)
	}

	// 2. Streaming stdout WAV with 0xFFFFFFFF data chunk size clamps cleanly to actual payload.
	streamingSz := uint32(0xFFFFFFFF)
	wavStream := buildTestWAV(1, 1, 48000, 16, nil, &streamingSz, wantPCM)
	got, err = ParsePCM48kMonoWAV(wavStream)
	if err != nil || !bytes.Equal(got, wantPCM) {
		t.Fatalf("streaming 0xFFFFFFFF WAV: got %x err=%v, want %x", got, err, wantPCM)
	}

	// 3. Reject malformed/unsupported WAV payloads.
	badCases := []struct {
		name string
		raw  []byte
	}{
		{"too short", []byte("RIFF\x00\x00\x00\x00WAVE")},
		{"bad magic", append([]byte("XXXX\x00\x00\x00\x00WAVE"), make([]byte, 40)...)},
		{"non-PCM format 3", buildTestWAV(3, 1, 48000, 16, nil, nil, wantPCM)},
		{"stereo channels", buildTestWAV(1, 2, 48000, 16, nil, nil, wantPCM)},
		{"wrong sample rate 24k", buildTestWAV(1, 1, 24000, 16, nil, nil, wantPCM)},
		{"wrong bit depth 8", buildTestWAV(1, 1, 48000, 8, nil, nil, wantPCM)},
		{"non-data chunk exceeds length", func() []byte {
			b := make([]byte, 44)
			copy(b[0:4], "RIFF")
			copy(b[8:12], "WAVE")
			copy(b[12:16], "JUNK")
			binary.LittleEndian.PutUint32(b[16:20], 9999)
			return b
		}()},
		{"short fmt chunk (<16)", func() []byte {
			b := make([]byte, 48)
			copy(b[0:4], "RIFF")
			copy(b[8:12], "WAVE")
			copy(b[12:16], "fmt ")
			binary.LittleEndian.PutUint32(b[16:20], 8)
			return b
		}()},
		{"missing data chunk", func() []byte {
			w := buildTestWAV(1, 1, 48000, 16, nil, nil, nil)
			out := append([]byte(nil), w[:36]...)
			out = append(out, 'J', 'U', 'N', 'K', 0, 0, 0, 0) // len == 44, valid fmt, no data chunk
			return out
		}()},
	}
	for _, tc := range badCases {
		if _, err := ParsePCM48kMonoWAV(tc.raw); err == nil {
			t.Errorf("%s: expected ParsePCM48kMonoWAV error, got nil", tc.name)
		}
	}
}

func TestVolumeNormalizationAndScalePCM16LEEdgeCases(t *testing.T) {
	t.Parallel()
	if got := NormalizeVolumePercent(0); got != DefaultVolumePercent {
		t.Fatalf("NormalizeVolumePercent(0) = %d, want %d", got, DefaultVolumePercent)
	}
	if got := NormalizeVolumePercent(MinVolumePercent - 1); got != DefaultVolumePercent {
		t.Fatalf("below min = %d, want %d", got, DefaultVolumePercent)
	}
	if got := NormalizeVolumePercent(MaxVolumePercent + 1); got != DefaultVolumePercent {
		t.Fatalf("above max = %d, want %d", got, DefaultVolumePercent)
	}
	if got := NormalizeVolumePercent(75); got != 75 {
		t.Fatalf("NormalizeVolumePercent(75) = %d, want 75", got)
	}
	if got := EffectiveVolumeGain(100); math.Abs(got-BaseVolumeGain) > 1e-9 {
		t.Fatalf("EffectiveVolumeGain(100) = %v, want %v", got, BaseVolumeGain)
	}

	// Odd trailing byte is left untouched while full 16-bit samples scale/clamp properly.
	pcm := make([]byte, 5)
	negSample := int16(-20000)
	binary.LittleEndian.PutUint16(pcm[0:2], uint16(20000))
	binary.LittleEndian.PutUint16(pcm[2:4], uint16(negSample))
	pcm[4] = 0xAB
	ScalePCM16LEInPlace(pcm, 2.0)
	if int16(binary.LittleEndian.Uint16(pcm[0:2])) != math.MaxInt16 ||
		int16(binary.LittleEndian.Uint16(pcm[2:4])) != math.MinInt16 ||
		pcm[4] != 0xAB {
		t.Fatalf("unexpected clamped odd-length PCM: %x", pcm)
	}

	// Gain == 1.0 is a no-op; negative gain zeroes only complete samples.
	pcm2 := []byte{0x01, 0x02, 0x7F}
	ScalePCM16LEInPlace(pcm2, 1.0)
	if !bytes.Equal(pcm2, []byte{0x01, 0x02, 0x7F}) {
		t.Fatalf("gain=1.0 mutated PCM: %x", pcm2)
	}
	ScalePCM16LEInPlace(pcm2, -1.0)
	if !bytes.Equal(pcm2, []byte{0x00, 0x00, 0x7F}) {
		t.Fatalf("negative gain did not zero complete samples cleanly: %x", pcm2)
	}
}

func TestScalePCM16LENaNInfAndHugeGain(t *testing.T) {
	t.Parallel()
	makePCM := func(v int16) []byte {
		b := make([]byte, 2)
		binary.LittleEndian.PutUint16(b, uint16(v))
		return b
	}
	readSample := func(b []byte) int16 {
		return int16(binary.LittleEndian.Uint16(b))
	}

	for _, g := range []float64{math.NaN(), math.Inf(-1), -1.0, 0.0} {
		pcm := makePCM(10000)
		ScalePCM16LEInPlace(pcm, g)
		if s := readSample(pcm); s != 0 {
			t.Fatalf("ScalePCM16LEInPlace(gain=%v) = %d, want 0", g, s)
		}
	}
	for _, g := range []float64{math.Inf(1), 1e30} {
		pcm := makePCM(10000)
		ScalePCM16LEInPlace(pcm, g)
		if s := readSample(pcm); s != math.MaxInt16 {
			t.Fatalf("ScalePCM16LEInPlace(gain=%v) = %d, want MaxInt16", g, s)
		}
	}
}

func TestReadAndNormalizeOpusBodyChunkedAndBE16(t *testing.T) {
	t.Parallel()
	le32 := makeDummyOpusLE32(3)
	be16 := makeDummyOpusBE16(3)

	// 1. Known Content-Length LE32.
	got, err := readAndNormalizeOpusBody(bytes.NewReader(le32), int64(len(le32)), "application/x-length-prefixed-opus", maxSynthesisOpusBytes, "/v1/tts")
	if err != nil || !bytes.Equal(got, le32) {
		t.Fatalf("Content-Length LE32 mismatch: err=%v len=%d", err, len(got))
	}

	// 2. Chunked BE16 transcodes directly without extra copy.
	gotBE, err := readAndNormalizeOpusBody(bytes.NewReader(be16), -1, "application/x-opus-framed", maxSynthesisOpusBytes, "/v1/tts")
	if err != nil || !bytes.Equal(gotBE, le32) {
		t.Fatalf("chunked BE16 mismatch: err=%v len=%d", err, len(gotBE))
	}

	// 3. Oversized (> opusBodyMaxPoolCap) chunked LE32 transfers buffer ownership cleanly.
	bigLE32 := makeDummyOpusLE32(45000) // 45000 * 7 = 315,000 bytes > 256 KiB pool cap
	gotBig, err := readAndNormalizeOpusBody(bytes.NewReader(bigLE32), -1, "application/x-length-prefixed-opus", maxSynthesisOpusBytes, "/v1/tts")
	if err != nil || !bytes.Equal(gotBig, bigLE32) {
		t.Fatalf("oversized chunked LE32 mismatch: err=%v len=%d want=%d", err, len(gotBig), len(bigLE32))
	}
}

func TestParseWAVMonoValidation(t *testing.T) {
	t.Parallel()
	badRate := makeTestWAV48kMono(100)
	binary.LittleEndian.PutUint32(badRate[24:28], 24000)
	if _, err := ParsePCM48kMonoWAV(badRate); err == nil {
		t.Fatal("expected 24kHz mono WAV rejected")
	}
	if _, err := ParsePCM48kMonoWAV(makeTestWAV(100, 2)); err == nil {
		t.Fatal("expected stereo WAV rejected by ParsePCM48kMonoWAV")
	}
	mono := makeTestWAV48kMono(100)
	if pcm, err := ParsePCM48kMonoWAV(mono); err != nil || len(pcm) != 200 {
		t.Fatalf("expected 200 bytes mono PCM, got len=%d err=%v", len(pcm), err)
	}
}

func TestReadBoundedOpusBody(t *testing.T) {
	t.Parallel()
	payload := []byte("0123456789abcdef")

	// Exact Content-Length fast path.
	got, err := readBoundedOpusBody(bytes.NewReader(payload), int64(len(payload)), 64)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("exact length: got=%q err=%v", got, err)
	}

	// Unknown Content-Length (-1) path.
	got, err = readBoundedOpusBody(bytes.NewReader(payload), -1, 64)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("unknown length: got=%q err=%v", got, err)
	}

	// Content-Length exceeds maxBytes.
	if _, err := readBoundedOpusBody(bytes.NewReader(payload), 100, 64); err == nil {
		t.Fatal("expected error for Content-Length > maxBytes")
	}

	// Unknown length exceeds maxBytes.
	if _, err := readBoundedOpusBody(bytes.NewReader(bytes.Repeat([]byte("a"), 65)), -1, 64); err == nil {
		t.Fatal("expected error for unknown-length body > maxBytes")
	}

	// Truncated body shorter than Content-Length.
	if _, err := readBoundedOpusBody(bytes.NewReader(payload[:5]), int64(len(payload)), 64); err == nil {
		t.Fatal("expected error for truncated body")
	}

	// Body with extra trailing bytes beyond positive Content-Length (still within maxBytes).
	got, err = readBoundedOpusBody(bytes.NewReader(payload), 10, 64)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("extra trailing within limit: got=%q err=%v", got, err)
	}

	// Body with extra trailing bytes exceeding maxBytes.
	if _, err := readBoundedOpusBody(bytes.NewReader(bytes.Repeat([]byte("x"), 65)), 10, 64); err == nil {
		t.Fatal("expected error for trailing bytes pushing past maxBytes")
	}
}
