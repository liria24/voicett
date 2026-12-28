package speech

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

const (
	// HandoffCloseCode is the non-normal WebSocket close code (outside 1000/1001) sent when closing
	// Gateway and Voice Gateway connections during a deploy handoff so Discord preserves the session
	// and VC presence for seamless RESUME by the replacement container.
	HandoffCloseCode = 4000
	// MaxGuildQueueSize bounds per-guild pending messages during worker cold start or playback.
	MaxGuildQueueSize = 32
)

var ErrGuildQueueFull = errors.New("speech: guild utterance queue full (32)")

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

// connPhase models the mutually exclusive connection lifecycle phases of a guildSession.
type connPhase uint8

const (
	connPhaseReady connPhase = iota
	connPhaseConnecting
	connPhaseAwaitingHandoff
	connPhaseReattaching
	connPhaseDisconnected
)

type guildSession struct {
	guildID        snowflake.ID
	voiceChannelID snowflake.ID
	textChannelID  snowflake.ID
	joinedAt       time.Time
	autoReadVCChat bool
	selfMute       bool
	selfDeaf       bool
	phase          connPhase
	moveGen        uint64
	voiceSessionID string
	voiceEndpoint  string
	voiceToken     string
	queue          *GuildQueue
	ctx            context.Context
	cancel         context.CancelFunc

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

func (s *guildSession) isTransitioning() bool {
	return s.phase == connPhaseConnecting || s.phase == connPhaseAwaitingHandoff || s.phase == connPhaseReattaching
}

func (s *guildSession) isActivelyMoving() bool {
	return s.phase == connPhaseConnecting || s.phase == connPhaseReattaching
}

func (s *guildSession) needsRemoteDisconnect() bool {
	return s.phase == connPhaseAwaitingHandoff || s.phase == connPhaseReattaching
}

func (s *guildSession) clearRemoteDisconnect() {
	if s.phase == connPhaseAwaitingHandoff || s.phase == connPhaseReattaching {
		s.phase = connPhaseConnecting
	}
}

func (s *guildSession) claimRemoteDisconnect() bool {
	if !s.needsRemoteDisconnect() {
		return false
	}
	s.phase = connPhaseDisconnected
	return true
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

// UtteranceTask represents a queued TTS message (one or more prosody chunks) for synthesis/playback.
type UtteranceTask struct {
	MessageID snowflake.ID     `json:"message_id,omitempty"`
	ChannelID snowflake.ID     `json:"channel_id,omitempty"`
	Request   SynthesisRequest `json:"request"`
	Chunks    []string         `json:"chunks"`
}

// GuildQueue is a per-guild bounded FIFO queue (capacity 32) that buffers incoming chat utterances
// while TTS workers are waking up or prior audio is playing.
type GuildQueue struct {
	mu       sync.Mutex
	capacity int
	items    []UtteranceTask
	signalCh chan struct{}
}

// NewGuildQueue initializes a GuildQueue with capacity (default 32).
func NewGuildQueue(capacity int) *GuildQueue {
	if capacity <= 0 {
		capacity = MaxGuildQueueSize
	}
	return &GuildQueue{
		capacity: capacity,
		items:    make([]UtteranceTask, 0, capacity),
		signalCh: make(chan struct{}, 1),
	}
}

func (q *GuildQueue) signal() {
	select {
	case q.signalCh <- struct{}{}:
	default:
	}
}

// Push appends task if below capacity; returns ErrGuildQueueFull when full.
func (q *GuildQueue) Push(task UtteranceTask) error {
	q.mu.Lock()
	if len(q.items) >= q.capacity {
		q.mu.Unlock()
		return ErrGuildQueueFull
	}
	q.items = append(q.items, task)
	q.mu.Unlock()
	q.signal()
	return nil
}

// PushFront prepends task to the head of the queue (used when returning an unstarted
// utterance during graceful drain so playback order is strictly preserved across handoff).
func (q *GuildQueue) PushFront(task UtteranceTask) {
	q.mu.Lock()
	q.items = append(q.items, UtteranceTask{})
	copy(q.items[1:], q.items[:len(q.items)-1])
	q.items[0] = task
	q.mu.Unlock()
	q.signal()
}

// Seed restores persisted pending utterances without dropping items if a prior PushFront
// temporarily exceeded capacity (e.g. 33 items). Subsequent Push calls still enforce capacity.
func (q *GuildQueue) Seed(tasks []UtteranceTask) {
	if len(tasks) == 0 {
		return
	}
	q.mu.Lock()
	for _, task := range tasks {
		if len(task.Chunks) == 0 && task.Request.Text == "" {
			continue
		}
		q.items = append(q.items, task)
	}
	hasItems := len(q.items) > 0
	q.mu.Unlock()
	if hasItems {
		q.signal()
	}
}

// Snapshot returns a shallow copy of all currently buffered tasks in FIFO order without removing them.
func (q *GuildQueue) Snapshot() []UtteranceTask {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	out := make([]UtteranceTask, len(q.items))
	copy(out, q.items)
	return out
}

// Peek returns the oldest queued item without removing it, or (UtteranceTask{}, false) if empty.
func (q *GuildQueue) Peek() (UtteranceTask, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return UtteranceTask{}, false
	}
	return q.items[0], true
}

// Pop removes and returns the oldest queued item, or (UtteranceTask{}, false) if empty.
func (q *GuildQueue) Pop() (UtteranceTask, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return UtteranceTask{}, false
	}
	item := q.items[0]
	// Shift and clear trailing slot to allow GC.
	copy(q.items, q.items[1:])
	q.items[len(q.items)-1] = UtteranceTask{}
	q.items = q.items[:len(q.items)-1]
	return item, true
}

// Clear drops all queued items (used on /skip or VC disconnect).
func (q *GuildQueue) Clear() {
	q.mu.Lock()
	clear(q.items)
	q.items = q.items[:0]
	q.mu.Unlock()
}

// Len returns the number of currently buffered items.
func (q *GuildQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

// WaitOrStop blocks until an item is available, stopCh is closed, or ctx is cancelled.
// If stopCh is already closed, WaitOrStop returns immediately without popping any item.
func (q *GuildQueue) WaitOrStop(ctx context.Context, stopCh <-chan struct{}) (UtteranceTask, bool) {
	for {
		if stopCh != nil {
			select {
			case <-stopCh:
				return UtteranceTask{}, false
			default:
			}
		}
		if item, ok := q.Pop(); ok {
			return item, true
		}
		select {
		case <-ctx.Done():
			return UtteranceTask{}, false
		case <-stopCh:
			return UtteranceTask{}, false
		case <-q.signalCh:
		}
	}
}
