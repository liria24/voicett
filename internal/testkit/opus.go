package testkit

import "encoding/binary"

// DefaultOpusPacket is a standard 3-byte Opus DTX silence packet used in test fixtures.
var DefaultOpusPacket = []byte{0xF8, 0xFF, 0xFE}

// EncodeOpusLE32 packs raw Opus packets into the LE32 length-prefixed stream format.
func EncodeOpusLE32(frames ...[]byte) []byte {
	total := 0
	for _, f := range frames {
		total += 4 + len(f)
	}
	buf := make([]byte, 0, total)
	var hdr [4]byte
	for _, f := range frames {
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(f)))
		buf = append(buf, hdr[:]...)
		buf = append(buf, f...)
	}
	return buf
}

// MakeOpusLE32 builds an LE32 length-prefixed Opus blob containing n identical 3-byte frames.
func MakeOpusLE32(n int) []byte {
	if n <= 0 {
		return nil
	}
	buf := make([]byte, 0, n*(4+len(DefaultOpusPacket)))
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(DefaultOpusPacket)))
	for range n {
		buf = append(buf, hdr[:]...)
		buf = append(buf, DefaultOpusPacket...)
	}
	return buf
}

// MakeTaggedOpusLE32 builds n LE32 Opus frames tagged with a fixed marker byte and index.
func MakeTaggedOpusLE32(n int, tag byte) []byte {
	if n <= 0 {
		return nil
	}
	buf := make([]byte, 0, n*8)
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], 4)
	for i := range n {
		buf = append(buf, hdr[:]...)
		buf = append(buf, tag, byte(i>>8), byte(i), 0xEE)
	}
	return buf
}

// MakeDistinctOpusFrames returns n distinct 4-byte test Opus packets.
func MakeDistinctOpusFrames(n int) [][]byte {
	out := make([][]byte, n)
	for i := range n {
		out[i] = []byte{0xF8, byte(i >> 8), byte(i), 0xAB}
	}
	return out
}
