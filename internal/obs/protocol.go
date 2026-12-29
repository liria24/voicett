package obs

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
)

const (
	// BinaryKindRawOpusBatch carries 1..N raw 20ms Opus packets for WebCodecs AudioDecoder clients.
	// Wire format: [uint8 kind=0x01][uint64 BE utterance_seq][uint32 BE first_frame_seq] followed by
	// one or more [uint16 BE pkt_len][opus_bytes...].
	BinaryKindRawOpusBatch byte = 0x01
	// BinaryKindOggOpusUtterance carries one complete RFC 7845 whole-utterance Ogg Opus container
	// for fallback decodeAudioData() clients.
	// Wire format: [uint8 kind=0x02][uint64 BE utterance_seq][uint32 BE total_frames][uint32 BE ogg_len][ogg_bytes...].
	BinaryKindOggOpusUtterance byte = 0x02

	// CloseCodeHandoff signals graceful deploy handoff reconnect with client jitter.
	CloseCodeHandoff = 4000
	// CloseCodeUnauthorized signals invalid or missing OBS session token.
	CloseCodeUnauthorized = 4001
	// CloseCodeTooManyConnections signals that the per-session WS client cap (4) was exceeded.
	CloseCodeTooManyConnections = 4008
	// CloseCodeSessionClosed signals that the backing stream session was closed or rotated.
	CloseCodeSessionClosed = 4010
)

var (
	// ErrInvalidBinaryFrame is returned when a binary OBS WS frame fails structural validation.
	ErrInvalidBinaryFrame = errors.New("obs: invalid binary frame")
)

// ClientCaps declares audio decoder capabilities reported by the OBS overlay client on auth.
type ClientCaps struct {
	WebCodecs bool `json:"webcodecs"`
}

// ClientMessage represents inbound JSON control frames from the OBS overlay browser source.
type ClientMessage struct {
	Type          string     `json:"type"`
	Token         string     `json:"token,omitempty"`
	LastAckSeq    uint64     `json:"last_ack_seq,omitempty"`
	LastPlayedSeq uint64     `json:"last_played_seq,omitempty"`
	Caps          ClientCaps `json:"caps,omitempty"`
	Visible       *bool      `json:"visible,omitempty"`
	BufferedMs    int        `json:"buffered_ms,omitempty"`
	Paused        bool       `json:"paused,omitempty"`
}

// ServerReadyMessage is sent immediately after first-frame auth succeeds.
type ServerReadyMessage struct {
	Type          string `json:"type"`
	SessionID     string `json:"session_id"`
	Resumed       bool   `json:"resumed"`
	AudibleLeader bool   `json:"audible_leader"`
	NextSeq       uint64 `json:"next_seq"`
}

// ServerLeaderStateMessage notifies a client when Single-Audible-Leader ownership changes.
type ServerLeaderStateMessage struct {
	Type          string `json:"type"`
	AudibleLeader bool   `json:"audible_leader"`
}

// ServerUtteranceStartMessage announces an upcoming utterance and optional transient caption.
type ServerUtteranceStartMessage struct {
	Type            string `json:"type"`
	Seq             uint64 `json:"seq"`
	SourceMsgID     string `json:"source_msg_id,omitempty"`
	VolumePct       int    `json:"volume_pct"`
	Codec           string `json:"codec"` // "opus" | "ogg_opus" | "caption_only"
	SampleRate      int    `json:"sample_rate"`
	InputSampleRate int    `json:"input_sample_rate"`
	Caption         string `json:"caption,omitempty"`
	Author          string `json:"author,omitempty"`
	CreditLabel     string `json:"credit_label,omitempty"`
}

// ServerUtteranceEndMessage marks clean completion of utterance seq.
type ServerUtteranceEndMessage struct {
	Type        string `json:"type"`
	Seq         uint64 `json:"seq"`
	TotalFrames int    `json:"total_frames"`
}

// ServerCancelUtteranceMessage immediately stops playback and clears captions for a moderated utterance.
type ServerCancelUtteranceMessage struct {
	Type        string `json:"type"`
	Seq         uint64 `json:"seq,omitempty"`
	SourceMsgID string `json:"source_msg_id,omitempty"`
}

// ServerDrainNoticeMessage informs connected OBS clients of an imminent deploy handoff so they
// reconnect with randomized jitter after reconnect_after_ms.
type ServerDrainNoticeMessage struct {
	Type             string `json:"type"`
	ReconnectAfterMs int    `json:"reconnect_after_ms"`
}

// GenerateOBSToken generates a 256-bit CSPRNG lowercase hex token for OBS Browser Source URL fragments.
func GenerateOBSToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// HashOBSToken computes the canonical lowercase SHA-256 hex digest persisted in stream_sessions.obs_token_hash.
func HashOBSToken(rawToken string) string {
	trimmed := strings.TrimSpace(rawToken)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:])
}

// EncodeRawOpusBatchFrame encodes 1..N raw Opus packets into a single kind=0x01 WebSocket binary frame.
func EncodeRawOpusBatchFrame(utteranceSeq uint64, firstFrameSeq uint32, packets [][]byte) ([]byte, error) {
	if len(packets) == 0 {
		return nil, ErrEmptyOpusFrames
	}
	size := 1 + 8 + 4
	for _, p := range packets {
		if len(p) == 0 || len(p) > 0xffff {
			return nil, ErrInvalidOpusFrame
		}
		size += 2 + len(p)
	}
	buf := make([]byte, size)
	buf[0] = BinaryKindRawOpusBatch
	binary.BigEndian.PutUint64(buf[1:9], utteranceSeq)
	binary.BigEndian.PutUint32(buf[9:13], firstFrameSeq)
	off := 13
	for _, p := range packets {
		binary.BigEndian.PutUint16(buf[off:off+2], uint16(len(p)))
		off += 2
		copy(buf[off:off+len(p)], p)
		off += len(p)
	}
	return buf, nil
}

// DecodeRawOpusBatchFrame parses a kind=0x01 binary frame into (utteranceSeq, firstFrameSeq, packets).
func DecodeRawOpusBatchFrame(raw []byte) (uint64, uint32, [][]byte, error) {
	if len(raw) < 15 || raw[0] != BinaryKindRawOpusBatch {
		return 0, 0, nil, ErrInvalidBinaryFrame
	}
	uttSeq := binary.BigEndian.Uint64(raw[1:9])
	firstFrame := binary.BigEndian.Uint32(raw[9:13])
	off := 13
	var packets [][]byte
	for off < len(raw) {
		if off+2 > len(raw) {
			return 0, 0, nil, ErrInvalidBinaryFrame
		}
		pktLen := int(binary.BigEndian.Uint16(raw[off : off+2]))
		off += 2
		if pktLen == 0 || off+pktLen > len(raw) {
			return 0, 0, nil, ErrInvalidBinaryFrame
		}
		pkt := make([]byte, pktLen)
		copy(pkt, raw[off:off+pktLen])
		packets = append(packets, pkt)
		off += pktLen
	}
	if len(packets) == 0 {
		return 0, 0, nil, ErrInvalidBinaryFrame
	}
	return uttSeq, firstFrame, packets, nil
}

// EncodeOggOpusUtteranceFrame encodes a whole-utterance Ogg Opus blob into a kind=0x02 binary frame.
func EncodeOggOpusUtteranceFrame(utteranceSeq uint64, totalFrames uint32, oggBlob []byte) ([]byte, error) {
	if len(oggBlob) == 0 {
		return nil, ErrInvalidBinaryFrame
	}
	buf := make([]byte, 1+8+4+4+len(oggBlob))
	buf[0] = BinaryKindOggOpusUtterance
	binary.BigEndian.PutUint64(buf[1:9], utteranceSeq)
	binary.BigEndian.PutUint32(buf[9:13], totalFrames)
	binary.BigEndian.PutUint32(buf[13:17], uint32(len(oggBlob)))
	copy(buf[17:], oggBlob)
	return buf, nil
}

// DecodeOggOpusUtteranceFrame parses a kind=0x02 binary frame into (utteranceSeq, totalFrames, oggBlob).
func DecodeOggOpusUtteranceFrame(raw []byte) (uint64, uint32, []byte, error) {
	if len(raw) < 18 || raw[0] != BinaryKindOggOpusUtterance {
		return 0, 0, nil, ErrInvalidBinaryFrame
	}
	uttSeq := binary.BigEndian.Uint64(raw[1:9])
	totalFrames := binary.BigEndian.Uint32(raw[9:13])
	oggLen := int(binary.BigEndian.Uint32(raw[13:17]))
	if oggLen <= 0 || 17+oggLen != len(raw) {
		return 0, 0, nil, ErrInvalidBinaryFrame
	}
	blob := make([]byte, oggLen)
	copy(blob, raw[17:])
	return uttSeq, totalFrames, blob, nil
}
