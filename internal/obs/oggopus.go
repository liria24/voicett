package obs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
)

const (
	// OpusOutputSampleRate is the RFC 7845 / WebCodecs mandatory 48 kHz Opus output timebase.
	OpusOutputSampleRate = 48000
	// OpusInputSampleRate is the native VOICEVOX / Chibi-TTS / Open JTalk synthesis sample rate.
	OpusInputSampleRate = 24000
	// OpusFrameSamples48k is one 20ms Opus frame at 48 kHz (48000 * 0.020 = 960).
	OpusFrameSamples48k = 960
	// OpusPreSkip48k is the standard libopus 6.5ms encoder lookahead pre-skip at 48 kHz.
	OpusPreSkip48k = 312
	// MaxOggOpusPacketBytes caps single raw Opus packets muxed into Ogg pages.
	MaxOggOpusPacketBytes = 4096
	// MaxOggOpusUtteranceFrames caps whole-utterance Ogg fallback buffering (~40s at 20ms/frame).
	MaxOggOpusUtteranceFrames = 2000

	oggFlagBOS = 0x02
	oggFlagEOS = 0x04

	oggMaxSegmentsPerPage = 255
	maxOpusVendorBytes    = 128
)

var (
	// ErrEmptyOpusFrames is returned when MuxOggOpus is called with no frames.
	ErrEmptyOpusFrames = errors.New("obs: empty opus frames")
	// ErrInvalidOpusFrame is returned when an Opus frame is empty or exceeds MaxOggOpusPacketBytes.
	ErrInvalidOpusFrame = errors.New("obs: invalid opus frame size")
)

// oggCRCTable holds the precomputed un-reflected CRC-32 lookup table defined by RFC 3533
// (generator polynomial 0x04c11db7, MSB-first, initial value 0, no final XOR).
var oggCRCTable = func() [256]uint32 {
	var tbl [256]uint32
	for i := range 256 {
		r := uint32(i) << 24
		for range 8 {
			if r&0x80000000 != 0 {
				r = (r << 1) ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		tbl[i] = r
	}
	return tbl
}()

// OggCRC32 computes the RFC 3533 Ogg page checksum over page (with checksum bytes 22..25 zeroed).
func OggCRC32(data []byte) uint32 {
	var crc uint32
	for _, b := range data {
		crc = (crc << 8) ^ oggCRCTable[((crc>>24)&0xff)^uint32(b)]
	}
	return crc
}

// OpusHeadMono24k builds the 19-byte RFC 7845 OpusHead identification header for mono 24 kHz input
// decoded on the mandatory 48 kHz Opus timebase (also matching WebCodecs AudioDecoderConfig.description).
func OpusHeadMono24k() []byte {
	hdr := make([]byte, 19)
	copy(hdr[0:8], "OpusHead")
	hdr[8] = 1 // Version 1
	hdr[9] = 1 // Channel count: mono
	binary.LittleEndian.PutUint16(hdr[10:12], OpusPreSkip48k)
	binary.LittleEndian.PutUint32(hdr[12:16], OpusInputSampleRate)
	binary.LittleEndian.PutUint16(hdr[16:18], 0) // Output gain: 0 dB
	hdr[18] = 0                                  // Channel mapping family 0
	return hdr
}

// OpusTagsPacket builds a minimal RFC 7845 OpusTags comment header packet.
func OpusTagsPacket(vendor string) []byte {
	if vendor == "" {
		vendor = "voicett"
	}
	vBytes := []byte(vendor)
	if len(vBytes) > maxOpusVendorBytes {
		vBytes = vBytes[:maxOpusVendorBytes]
	}
	pkt := make([]byte, 8+4+len(vBytes)+4)
	copy(pkt[0:8], "OpusTags")
	binary.LittleEndian.PutUint32(pkt[8:12], uint32(len(vBytes)))
	copy(pkt[12:12+len(vBytes)], vBytes)
	binary.LittleEndian.PutUint32(pkt[12+len(vBytes):], 0) // 0 user comments
	return pkt
}

// MuxOggOpus wraps a complete utterance's 20ms raw Opus frames into an RFC 7845 compliant
// whole-utterance Ogg Opus container without re-encoding (0 CGO, 0 transcode CPU).
// Whole-utterance muxing avoids mid-utterance decoder resets (click/pop noise) in decodeAudioData().
func MuxOggOpus(frames [][]byte) ([]byte, error) {
	return muxOggOpusWithSerial(frames, rand.Uint32())
}

func muxOggOpusWithSerial(frames [][]byte, serial uint32) ([]byte, error) {
	if len(frames) == 0 {
		return nil, ErrEmptyOpusFrames
	}
	if len(frames) > MaxOggOpusUtteranceFrames {
		return nil, fmt.Errorf("obs: frame count %d exceeds limit %d", len(frames), MaxOggOpusUtteranceFrames)
	}
	estBytes := 128
	for _, f := range frames {
		if len(f) == 0 || len(f) > MaxOggOpusPacketBytes {
			return nil, ErrInvalidOpusFrame
		}
		estBytes += len(f) + 4
	}

	out := make([]byte, 0, estBytes)
	var pageSeq uint32

	// Page 0: BOS OpusHead (granule_position = 0).
	headPkt := OpusHeadMono24k()
	out = appendOggPage(out, oggFlagBOS, 0, serial, pageSeq, [][]byte{headPkt})
	pageSeq++

	// Page 1: OpusTags (granule_position = 0).
	tagsPkt := OpusTagsPacket("voicett")
	out = appendOggPage(out, 0, 0, serial, pageSeq, [][]byte{tagsPkt})
	pageSeq++

	// Audio pages: pack packets up to 255 lacing segments per page.
	// RFC 7845 §4: each 20ms Opus packet produces 960 decoded 48 kHz samples (including pre_skip in packet 0),
	// so granule_position advances by exactly 960 per frame and equals totalFrames*960 on the EOS page.
	var (
		batch        [][]byte
		segCount     int
		totalSamples uint64
	)
	flushAudio := func(eos bool) {
		if len(batch) == 0 {
			return
		}
		var flags byte
		if eos {
			flags = oggFlagEOS
		}
		out = appendOggPage(out, flags, totalSamples, serial, pageSeq, batch)
		pageSeq++
		batch = batch[:0]
		segCount = 0
	}

	for i, pkt := range frames {
		neededSegs := (len(pkt) / 255) + 1
		if segCount > 0 && segCount+neededSegs > oggMaxSegmentsPerPage {
			flushAudio(false)
		}
		batch = append(batch, pkt)
		segCount += neededSegs
		totalSamples += OpusFrameSamples48k
		if i == len(frames)-1 {
			flushAudio(true)
		}
	}

	return out, nil
}

func appendOggPage(dst []byte, headerType byte, granulePos uint64, serial, pageSeq uint32, packets [][]byte) []byte {
	var segs [oggMaxSegmentsPerPage]byte
	segLen := 0
	payloadLen := 0
	for _, pkt := range packets {
		rem := len(pkt)
		for rem >= 255 {
			segs[segLen] = 255
			segLen++
			rem -= 255
		}
		segs[segLen] = byte(rem)
		segLen++
		payloadLen += len(pkt)
	}

	start := len(dst)
	pageSize := 27 + segLen + payloadLen
	if cap(dst)-len(dst) < pageSize {
		grown := make([]byte, len(dst), len(dst)+pageSize+256)
		copy(grown, dst)
		dst = grown
	}
	dst = dst[:start+pageSize]
	page := dst[start : start+pageSize]

	copy(page[0:4], "OggS")
	page[4] = 0 // stream_structure_version
	page[5] = headerType
	binary.LittleEndian.PutUint64(page[6:14], granulePos)
	binary.LittleEndian.PutUint32(page[14:18], serial)
	binary.LittleEndian.PutUint32(page[18:22], pageSeq)
	// Bytes 22..25 MUST be zero while computing CRC.
	page[22], page[23], page[24], page[25] = 0, 0, 0, 0
	page[26] = byte(segLen)
	copy(page[27:27+segLen], segs[:segLen])

	off := 27 + segLen
	for _, pkt := range packets {
		copy(page[off:off+len(pkt)], pkt)
		off += len(pkt)
	}

	crc := OggCRC32(page)
	binary.LittleEndian.PutUint32(page[22:26], crc)
	return dst
}
