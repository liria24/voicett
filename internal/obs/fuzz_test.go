package obs

import (
	"bytes"
	"testing"
)

func FuzzDecodeRawOpusBatchFrame(f *testing.F) {
	if valid, err := EncodeRawOpusBatchFrame(1, 0, [][]byte{{0xF8, 0xFF, 0xFE}, {0xFC, 0x01}}); err == nil {
		f.Add(valid)
	}
	f.Add([]byte{})
	f.Add([]byte{0x01, 0x00, 0x00, 0x00})
	f.Fuzz(func(t *testing.T, raw []byte) {
		seq, firstFrame, pkts, err := DecodeRawOpusBatchFrame(raw)
		if err != nil {
			return
		}
		reencoded, err := EncodeRawOpusBatchFrame(seq, firstFrame, pkts)
		if err != nil {
			t.Fatalf("re-encoding decoded batch frame failed: %v", err)
		}
		if !bytes.Equal(reencoded, raw) {
			t.Fatalf("roundtrip mismatch: decoded then encoded differs from original")
		}
	})
}

func FuzzDecodeOggOpusUtteranceFrame(f *testing.F) {
	if valid, err := EncodeOggOpusUtteranceFrame(7, 3, []byte("OggS\x00\x02")); err == nil {
		f.Add(valid)
	}
	f.Add([]byte{})
	f.Add([]byte{0x02, 0x00, 0x00})
	f.Fuzz(func(t *testing.T, raw []byte) {
		seq, total, blob, err := DecodeOggOpusUtteranceFrame(raw)
		if err != nil {
			return
		}
		reencoded, err := EncodeOggOpusUtteranceFrame(seq, total, blob)
		if err != nil {
			t.Fatalf("re-encoding decoded utterance frame failed: %v", err)
		}
		if !bytes.Equal(reencoded, raw) {
			t.Fatalf("roundtrip mismatch for OggOpus utterance frame")
		}
	})
}

func FuzzMuxOggOpus(f *testing.F) {
	f.Add([]byte{0xF8, 0xFF, 0xFE}, []byte{0xF8, 0xFF, 0xFE})
	f.Add([]byte{0xFC, 0x01, 0x02, 0x03}, []byte{})
	f.Add([]byte{}, []byte{})
	f.Fuzz(func(t *testing.T, pkt1, pkt2 []byte) {
		var frames [][]byte
		if len(pkt1) > 0 {
			frames = append(frames, pkt1)
		}
		if len(pkt2) > 0 {
			frames = append(frames, pkt2)
		}
		ogg, err := MuxOggOpus(frames)
		if err == nil {
			if !bytes.HasPrefix(ogg, []byte("OggS")) {
				t.Fatalf("MuxOggOpus succeeded without OggS header magic")
			}
		}
	})
}
