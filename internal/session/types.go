package session

import (
	"context"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
)

// SessionKey uniquely identifies a reading session across platforms.
// Examples: "discord:vc:1234567890" / "stream:ws_01J...:sess_01J..."
type SessionKey string

// DiscordSessionKey builds the canonical SessionKey for a Discord guild VC session.
func DiscordSessionKey(guildID snowflake.ID) SessionKey {
	return SessionKey("discord:vc:" + guildID.String())
}

// StreamSessionKey builds the canonical SessionKey for a livestream reading session.
func StreamSessionKey(workspaceID, sessionID string) SessionKey {
	return SessionKey("stream:" + workspaceID + ":" + sessionID)
}

// SessionMode distinguishes Discord VC sessions from livestream chat sessions.
type SessionMode uint8

const (
	SessionModeDiscordVC SessionMode = iota + 1
	SessionModeLivestream
)

// RoleFlags is a bitmask of platform-agnostic sender roles for speaker tiering and priority rules.
type RoleFlags uint32

const (
	RoleBroadcaster RoleFlags = 1 << iota
	RoleModerator
	RoleVIP
	RoleSubscriber
)

// ActorRef identifies a message author. DisplayName is strictly transient (never logged or persisted).
type ActorRef struct {
	Platform    string // "discord" | "twitch" | "youtube"
	ExternalID  string // platform user/channel ID
	DisplayName string // transient only (never persisted to logs/DB)
	RoleFlags   RoleFlags
}

// InboundMessage is the normalized ingestion envelope produced by any ChatSource.
type InboundMessage struct {
	WorkspaceID     string
	SessionKey      SessionKey
	Source          string // "discord" | "twitch" | "youtube"
	SourceMessageID string // dedup + moderation cancel key
	Actor           ActorRef
	RawText         string
	EmoteSpans      []speech.TextSpan // platform-supplied emote offsets for O(N) stripping
	Priority        uint8             // 0: normal, 1: superchat/cheer/bits, 2: system/broadcaster
	ReceivedAt      time.Time
}

// ModerationEvent requests immediate queue removal and/or active-playback cancellation.
type ModerationEvent struct {
	SessionKey      SessionKey
	Source          string
	TargetMessageID string // empty when targeting all messages by TargetActorID
	TargetActorID   string
	ClearAll        bool
}

// UtteranceMeta carries per-utterance playback metadata for AudioSink consumers.
// CaptionText and CaptionAuthor are transient in-memory fields and must NEVER be logged or persisted.
type UtteranceMeta struct {
	UtteranceSeq    uint64
	WorkspaceID     string
	SessionKey      SessionKey
	Source          string
	SourceMessageID string
	ActorExternalID string
	Provider        string
	StyleID         int
	VoiceID         string
	VolumePercent   int
	CreditLabel     string
	CaptionText     string
	CaptionAuthor   string
}

// AudioSink consumes canonical Opus streams or pre-buffered Opus blobs.
type AudioSink interface {
	Kind() string // "discord_voice" | "obs_ws"
	// NeedsServerVolumeRescale returns true for Discord UDP (no client gain control)
	// and false for OBS Browser Source (browser GainNode applies VolumePercent at 0 server CPU).
	NeedsServerVolumeRescale() bool
	// PlayStream consumes frames from stream (progressive or cached) until EOF, skip, or ctx cancel.
	PlayStream(ctx context.Context, meta UtteranceMeta, stream speech.OpusStream) error
	// CancelCurrent immediately interrupts in-flight playback (used by /skip or chat moderation delete).
	CancelCurrent(utteranceSeq uint64)
	// ActiveClientCount returns connected listener/OBS count (0 pauses synthesis in Sleep-Safe mode).
	ActiveClientCount() int
	Close(ctx context.Context) error
}

// SpeakerResolver maps an InboundMessage to a SynthesisRequest and required credit attribution label.
type SpeakerResolver interface {
	Resolve(ctx context.Context, msg InboundMessage, needsServerVolumeRescale bool) (req speech.SynthesisRequest, creditLabel string, volumePercent int, err error)
}

// QueuePolicy defines Pre-TTS Shedding, queue bounds, TTLs, and synthesis hints for a ReadingSession.
type QueuePolicy struct {
	MaxQueueSize         int
	PriorityQueueSize    int
	WaitTTL              time.Duration
	PriorityWaitTTL      time.Duration
	DefaultSpeedScale    float64
	BurstShortRuneCutoff int
	PreferBuffered       bool
	UserCooldown         time.Duration
	BurstDedupWindow     time.Duration
	MaxChunkRunes        int
	MaxMessageChunks     int
	SanitizeOptions      speech.LivestreamSanitizeOptions
	CaptionEnabled       bool
}

// DefaultLivestreamQueuePolicy returns the standard livestream Pre-TTS Shedding policy.
func DefaultLivestreamQueuePolicy() QueuePolicy {
	return QueuePolicy{
		MaxQueueSize:         12,
		PriorityQueueSize:    5,
		WaitTTL:              15 * time.Second,
		PriorityWaitTTL:      60 * time.Second,
		DefaultSpeedScale:    1.15,
		BurstShortRuneCutoff: 20,
		PreferBuffered:       true,
		UserCooldown:         3 * time.Second,
		BurstDedupWindow:     5 * time.Second,
		MaxChunkRunes:        speech.DefaultLivestreamMaxChunkRunes,
		MaxMessageChunks:     speech.DefaultLivestreamMaxMessageChunks,
		SanitizeOptions:      speech.DefaultLivestreamSanitizeOptions(),
		CaptionEnabled:       false,
	}
}
