package obs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

type parsedOggPage struct {
	headerType byte
	granulePos uint64
	serial     uint32
	pageSeq    uint32
	crcStored  uint32
	crcActual  uint32
	segments   []byte
	payload    []byte
}

func parseOggPages(t *testing.T, blob []byte) []parsedOggPage {
	t.Helper()
	var pages []parsedOggPage
	off := 0
	for off < len(blob) {
		if off+27 > len(blob) || string(blob[off:off+4]) != "OggS" {
			t.Fatalf("invalid OggS header at offset %d", off)
		}
		if blob[off+4] != 0 {
			t.Fatalf("unexpected Ogg structure version %d", blob[off+4])
		}
		segCount := int(blob[off+26])
		if off+27+segCount > len(blob) {
			t.Fatalf("truncated segment table at offset %d", off)
		}
		payloadLen := 0
		for i := range segCount {
			payloadLen += int(blob[off+27+i])
		}
		pageLen := 27 + segCount + payloadLen
		if off+pageLen > len(blob) {
			t.Fatalf("truncated page payload at offset %d", off)
		}
		pageCopy := append([]byte(nil), blob[off:off+pageLen]...)
		storedCRC := binary.LittleEndian.Uint32(pageCopy[22:26])
		pageCopy[22], pageCopy[23], pageCopy[24], pageCopy[25] = 0, 0, 0, 0
		actualCRC := OggCRC32(pageCopy)

		pages = append(pages, parsedOggPage{
			headerType: blob[off+5],
			granulePos: binary.LittleEndian.Uint64(blob[off+6 : off+14]),
			serial:     binary.LittleEndian.Uint32(blob[off+14 : off+18]),
			pageSeq:    binary.LittleEndian.Uint32(blob[off+18 : off+22]),
			crcStored:  storedCRC,
			crcActual:  actualCRC,
			segments:   append([]byte(nil), blob[off+27:off+27+segCount]...),
			payload:    append([]byte(nil), blob[off+27+segCount:off+pageLen]...),
		})
		off += pageLen
	}
	return pages
}

func reconstructAudioPackets(t *testing.T, pages []parsedOggPage) [][]byte {
	t.Helper()
	var out [][]byte
	var cur []byte
	for _, p := range pages[2:] {
		off := 0
		for _, seg := range p.segments {
			n := int(seg)
			cur = append(cur, p.payload[off:off+n]...)
			off += n
			if n < 255 {
				out = append(out, cur)
				cur = nil
			}
		}
	}
	if len(cur) != 0 {
		t.Fatalf("unterminated Ogg lacing packet (%d trailing bytes)", len(cur))
	}
	return out
}

func TestOpusHeadMono24kRFC7845(t *testing.T) {
	t.Parallel()
	head := OpusHeadMono24k()
	if len(head) != 19 {
		t.Fatalf("expected 19-byte OpusHead, got %d", len(head))
	}
	if string(head[0:8]) != "OpusHead" {
		t.Fatalf("unexpected magic: %q", string(head[0:8]))
	}
	if head[8] != 1 || head[9] != 1 || head[18] != 0 {
		t.Fatalf("unexpected version/channels/mapping: %v %v %v", head[8], head[9], head[18])
	}
	if got := binary.LittleEndian.Uint16(head[10:12]); got != OpusPreSkip48k {
		t.Fatalf("expected pre_skip=%d, got %d", OpusPreSkip48k, got)
	}
	if got := binary.LittleEndian.Uint32(head[12:16]); got != OpusInputSampleRate {
		t.Fatalf("expected input_sample_rate=%d, got %d", OpusInputSampleRate, got)
	}
	if got := binary.LittleEndian.Uint16(head[16:18]); got != 0 {
		t.Fatalf("expected output_gain=0, got %d", got)
	}
}

func TestOggCRC32KnownAnswerVectors(t *testing.T) {
	t.Parallel()
	// Independent RFC 3533 CRC-32 vectors (poly 0x04c11db7, init 0, MSB-first, no final XOR).
	cases := []struct {
		name string
		in   []byte
		want uint32
	}{
		{"empty", nil, 0x00000000},
		{"standard_check_123456789", []byte("123456789"), 0x89a1897f},
		{"minimal_oggs_bos_page", append([]byte("OggS\x00\x02"), make([]byte, 21)...), 0x7d65d742},
	}
	for _, tc := range cases {
		if got := OggCRC32(tc.in); got != tc.want {
			t.Errorf("%s: OggCRC32 = %#08x, want %#08x", tc.name, got, tc.want)
		}
	}
}

func TestMuxOggOpusWholeUtteranceValidation(t *testing.T) {
	t.Parallel()

	// Include 3-byte, exact 255-byte, exact 510-byte, 300-byte, and 4096-byte packets across >255 total segments.
	frames := make([][]byte, 0, 160)
	frames = append(frames,
		bytes.Repeat([]byte{0x11}, 255),
		bytes.Repeat([]byte{0x22}, 510),
		bytes.Repeat([]byte{0x33}, MaxOggOpusPacketBytes),
	)
	for i := range 150 {
		if i%10 == 0 {
			frames = append(frames, bytes.Repeat([]byte{0xAB}, 300))
		} else {
			frames = append(frames, []byte{0xF8, 0xFF, 0xFE})
		}
	}

	blob, err := muxOggOpusWithSerial(frames, 0x12345678)
	if err != nil {
		t.Fatalf("muxOggOpusWithSerial: %v", err)
	}

	pages := parseOggPages(t, blob)
	if len(pages) < 3 {
		t.Fatalf("expected >= 3 Ogg pages (OpusHead, OpusTags, Audio+), got %d", len(pages))
	}

	for i, p := range pages {
		if p.crcStored != p.crcActual {
			t.Fatalf("page %d CRC mismatch: stored=%#x actual=%#x", i, p.crcStored, p.crcActual)
		}
		if p.serial != 0x12345678 {
			t.Fatalf("page %d serial mismatch: %#x", i, p.serial)
		}
		if p.pageSeq != uint32(i) {
			t.Fatalf("page %d seq mismatch: got %d", i, p.pageSeq)
		}
	}

	// Verify exact-255 and exact-510 lacing terminator bytes (255, 0 and 255, 255, 0) on page 2.
	if len(pages[2].segments) < 5 ||
		pages[2].segments[0] != 255 || pages[2].segments[1] != 0 ||
		pages[2].segments[2] != 255 || pages[2].segments[3] != 255 || pages[2].segments[4] != 0 {
		t.Fatalf("invalid exact-255/510 lacing table: %v", pages[2].segments[:min(8, len(pages[2].segments))])
	}

	// Verify bit-exact packet reconstruction across all audio pages.
	reconstructed := reconstructAudioPackets(t, pages)
	if len(reconstructed) != len(frames) {
		t.Fatalf("reconstructed %d packets, want %d", len(reconstructed), len(frames))
	}
	for i := range frames {
		if !bytes.Equal(reconstructed[i], frames[i]) {
			t.Fatalf("packet %d payload mismatch: got %d bytes want %d", i, len(reconstructed[i]), len(frames[i]))
		}
	}

	// Page 0: BOS OpusHead
	if pages[0].headerType != oggFlagBOS || pages[0].granulePos != 0 || !bytes.Equal(pages[0].payload, OpusHeadMono24k()) {
		t.Fatalf("invalid BOS OpusHead page: %+v", pages[0])
	}
	// Page 1: OpusTags
	if pages[1].headerType != 0 || pages[1].granulePos != 0 || !bytes.HasPrefix(pages[1].payload, []byte("OpusTags")) {
		t.Fatalf("invalid OpusTags page: %+v", pages[1])
	}
	// Final audio page: EOS with exact 48 kHz granule position = totalFrames*960
	last := pages[len(pages)-1]
	wantGranule := uint64(len(frames)) * OpusFrameSamples48k
	if last.headerType != oggFlagEOS || last.granulePos != wantGranule {
		t.Fatalf("unexpected EOS page: flags=%#x granule=%d want=%d", last.headerType, last.granulePos, wantGranule)
	}
	for i := 2; i < len(pages)-1; i++ {
		if pages[i].headerType != 0 {
			t.Fatalf("intermediate audio page %d has unexpected flags %#x", i, pages[i].headerType)
		}
		if pages[i].granulePos == 0 || pages[i].granulePos >= wantGranule {
			t.Fatalf("intermediate audio page %d granule out of range: %d", i, pages[i].granulePos)
		}
	}

	// Single-frame boundary.
	singleBlob, err := MuxOggOpus([][]byte{{0xF8, 0xFF, 0xFE}})
	if err != nil {
		t.Fatalf("single-frame MuxOggOpus: %v", err)
	}
	singlePages := parseOggPages(t, singleBlob)
	if len(singlePages) != 3 || singlePages[2].granulePos != OpusFrameSamples48k || singlePages[2].headerType != oggFlagEOS {
		t.Fatalf("unexpected single-frame pages: %+v", singlePages)
	}

	// Error paths.
	if _, err := MuxOggOpus(nil); !errors.Is(err, ErrEmptyOpusFrames) {
		t.Fatalf("expected ErrEmptyOpusFrames, got %v", err)
	}
	if _, err := MuxOggOpus([][]byte{{}}); !errors.Is(err, ErrInvalidOpusFrame) {
		t.Fatalf("expected ErrInvalidOpusFrame for empty frame, got %v", err)
	}
	if _, err := MuxOggOpus([][]byte{make([]byte, MaxOggOpusPacketBytes+1)}); !errors.Is(err, ErrInvalidOpusFrame) {
		t.Fatalf("expected ErrInvalidOpusFrame for oversized packet, got %v", err)
	}
	tooMany := make([][]byte, MaxOggOpusUtteranceFrames+1)
	for i := range tooMany {
		tooMany[i] = []byte{0xF8, 0xFF, 0xFE}
	}
	if _, err := MuxOggOpus(tooMany); err == nil {
		t.Fatal("expected error when frame count exceeds MaxOggOpusUtteranceFrames")
	}
}

func TestBinaryFrameRoundTrip(t *testing.T) {
	t.Parallel()

	pkts := [][]byte{{0xF8, 0xFF, 0xFE}, {0x01, 0x02, 0x03, 0x04}}
	rawBatch, err := EncodeRawOpusBatchFrame(42, 8, pkts)
	if err != nil {
		t.Fatalf("EncodeRawOpusBatchFrame: %v", err)
	}
	seq, firstFrame, decoded, err := DecodeRawOpusBatchFrame(rawBatch)
	if err != nil || seq != 42 || firstFrame != 8 || len(decoded) != 2 || !bytes.Equal(decoded[0], pkts[0]) || !bytes.Equal(decoded[1], pkts[1]) {
		t.Fatalf("DecodeRawOpusBatchFrame mismatch: seq=%d first=%d pkts=%v err=%v", seq, firstFrame, decoded, err)
	}

	ogg, err := MuxOggOpus(pkts)
	if err != nil {
		t.Fatalf("MuxOggOpus: %v", err)
	}
	oggFrame, err := EncodeOggOpusUtteranceFrame(99, 2, ogg)
	if err != nil {
		t.Fatalf("EncodeOggOpusUtteranceFrame: %v", err)
	}
	seq2, total, gotOgg, err := DecodeOggOpusUtteranceFrame(oggFrame)
	if err != nil || seq2 != 99 || total != 2 || !bytes.Equal(gotOgg, ogg) {
		t.Fatalf("DecodeOggOpusUtteranceFrame mismatch: seq=%d total=%d len=%d err=%v", seq2, total, len(gotOgg), err)
	}
}
