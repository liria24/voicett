package speech

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

// HandoffCloseCode is the non-normal WebSocket close code (outside 1000/1001) sent when closing
// Gateway and Voice Gateway connections during a deploy handoff so Discord preserves the session
// and VC presence for seamless RESUME by the replacement container.
const HandoffCloseCode = 4000

// VoiceManager abstracts disgo voice.Manager for pipeline tests and runtime.
type VoiceManager interface {
	CreateConn(guildID snowflake.ID) voice.Conn
	GetConn(guildID snowflake.ID) voice.Conn
	Close(ctx context.Context)
}

type voiceConnRemover interface {
	RemoveConn(guildID snowflake.ID)
}

// VoiceChannelInspector inspects live Discord channel types and VC member occupancy.
type VoiceChannelInspector interface {
	IsStageChannel(channelID snowflake.ID) bool
	NonBotMemberCount(guildID, channelID snowflake.ID) (int, bool)
}

// VoiceMemberInspector optionally extends VoiceChannelInspector with exact per-user VC checks.
type VoiceMemberInspector interface {
	IsMemberInChannel(guildID, channelID, userID snowflake.ID) (inChannel bool, known bool)
}

// SessionSnapshot captures the persistent and live observability coordinates of an active guild VC session.
type SessionSnapshot struct {
	GuildID        snowflake.ID
	VoiceChannelID snowflake.ID
	TextChannelID  snowflake.ID
	JoinedAt       time.Time
	QueueDepth     int
	MemberCount    int
	AutoReadVCChat bool
}

// HandoffSessionState captures full active guild VC state and pending utterances for
// both saving into and restoring from deploy handoff snapshots.
type HandoffSessionState struct {
	GuildID           snowflake.ID
	VoiceChannelID    snowflake.ID
	TextChannelID     snowflake.ID
	AutoReadVCChat    bool
	SelfMute          bool
	SelfDeaf          bool
	VoiceSessionID    string
	VoiceEndpoint     string
	VoiceToken        string
	VCMemberIDs       []snowflake.ID
	PendingUtterances []UtteranceTask
	JoinedAt          time.Time
}

type guildSession struct {
	guildID               snowflake.ID
	voiceChannelID        snowflake.ID
	textChannelID         snowflake.ID
	joinedAt              time.Time
	autoReadVCChat        bool
	selfMute              bool
	selfDeaf              bool
	moving                bool
	awaitingHandoff       bool
	needsRemoteDisconnect bool
	moveGen               uint64
	voiceSessionID        string
	voiceEndpoint         string
	voiceToken            string
	queue                 *GuildQueue
	ctx                   context.Context
	cancel                context.CancelFunc

	// Fallback membership map when VoiceChannelInspector is unavailable (e.g. unit tests).
	vcMembers map[snowflake.ID]map[snowflake.ID]struct{}

	skipGen    atomic.Uint64
	workerOnce sync.Once

	mu             sync.Mutex
	conn           voice.Conn
	stream         *sessionOpusProvider
	workerDone     chan struct{}
	readyCh        chan struct{}
	synthCancel    context.CancelFunc
	preStartCancel context.CancelFunc
	moveCancel     context.CancelFunc
}

func (s *guildSession) readyWaitCh() <-chan struct{} {
	s.mu.Lock()
	if s.readyCh == nil {
		s.readyCh = make(chan struct{})
	}
	ch := s.readyCh
	s.mu.Unlock()
	return ch
}

func (s *guildSession) notifyReady() {
	s.mu.Lock()
	if s.readyCh != nil {
		close(s.readyCh)
		s.readyCh = nil
	}
	s.mu.Unlock()
}

func (s *guildSession) setMoveCancel(cancel context.CancelFunc) {
	s.mu.Lock()
	old := s.moveCancel
	s.moveCancel = cancel
	s.mu.Unlock()
	if old != nil {
		old()
	}
}

func (s *guildSession) getWorkerDone() <-chan struct{} {
	s.mu.Lock()
	ch := s.workerDone
	s.mu.Unlock()
	return ch
}

func (s *guildSession) setWorkerDone(ch chan struct{}) {
	s.mu.Lock()
	s.workerDone = ch
	s.mu.Unlock()
}

func (s *guildSession) getConn() voice.Conn {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	return c
}

func (s *guildSession) setConn(c voice.Conn) {
	s.mu.Lock()
	s.conn = c
	s.mu.Unlock()
}

func (s *guildSession) takeConn() voice.Conn {
	s.mu.Lock()
	c := s.conn
	s.conn = nil
	s.mu.Unlock()
	return c
}

func (s *guildSession) takeIfConn(target voice.Conn) bool {
	s.mu.Lock()
	if s.conn == target {
		s.conn = nil
		s.mu.Unlock()
		return true
	}
	s.mu.Unlock()
	return false
}

func (s *guildSession) getStream() *sessionOpusProvider {
	s.mu.Lock()
	st := s.stream
	s.mu.Unlock()
	return st
}

func (s *guildSession) setStream(st *sessionOpusProvider) {
	s.mu.Lock()
	old := s.stream
	s.stream = st
	s.mu.Unlock()
	if old != nil && old != st {
		old.Close()
	}
}
