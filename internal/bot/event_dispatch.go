package bot

import (
	"context"
	"log/slog"
	"math"
	"runtime/debug"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

const queueCompactThreshold = 64

type guildMsgQueue struct {
	items          []*events.GuildMessageCreate
	head           int
	running        bool
	recoveringREST bool
	bufferedLive   []*events.GuildMessageCreate
	idleCh         chan struct{}
}

func (q *guildMsgQueue) remaining() int {
	return len(q.items) - q.head
}

func (q *guildMsgQueue) pop() *events.GuildMessageCreate {
	ev := q.items[q.head]
	q.items[q.head] = nil
	q.head++
	if q.head == len(q.items) {
		q.items = nil
		q.head = 0
	} else if q.head >= queueCompactThreshold && q.head*2 >= len(q.items) {
		rem := len(q.items) - q.head
		next := make([]*events.GuildMessageCreate, rem)
		copy(next, q.items[q.head:])
		q.items = next
		q.head = 0
	}
	return ev
}

type orderedEventQueue struct {
	items   []bot.Event
	head    int
	running bool
}

func (q *orderedEventQueue) remaining() int {
	return len(q.items) - q.head
}

func (q *orderedEventQueue) pop() bot.Event {
	ev := q.items[q.head]
	q.items[q.head] = nil
	q.head++
	if q.head == len(q.items) {
		q.items = nil
		q.head = 0
	} else if q.head >= queueCompactThreshold && q.head*2 >= len(q.items) {
		rem := len(q.items) - q.head
		next := make([]bot.Event, rem)
		copy(next, q.items[q.head:])
		q.items = next
		q.head = 0
	}
	return ev
}

// trackedEventDispatcher is registered as a synchronous disgo EventListener (without
// bot.WithAsyncEventsEnabled) so it can:
//  1. Gate and track in-flight Gateway events and their sequence numbers atomically under d.mu
//     (with CloseAndWait), returning the contiguous completed sequence on timeout so no message is lost.
//  2. Preserve strict FIFO arrival order for:
//     - per-guild MESSAGE_CREATE bursts during RESUME and REST differential recovery (d.msgQueues[guildID])
//     - all lifecycle & voice events (VOICE_STATE_UPDATE / VOICE_SERVER_UPDATE -> RESUMED,
//     and READY -> GUILD_CREATE) on a single ordered queue (d.stateQueue) without blocking reads.
//  3. Run interactive slash commands / components / modals / autocomplete concurrently.
type trackedEventDispatcher struct {
	bot    *Bot
	logger *slog.Logger

	mu              sync.Mutex
	inFlight        int
	inFlightSeqs    map[int]int
	closed          bool
	idleCh          chan struct{}
	lastAcceptedSeq int
	drainDBCtx      context.Context
	drainDBCancel   context.CancelFunc

	msgMu     sync.Mutex
	msgQueues map[snowflake.ID]*guildMsgQueue

	stateMu    sync.Mutex
	stateQueue orderedEventQueue
}

var _ bot.EventListener = (*trackedEventDispatcher)(nil)

func newTrackedEventDispatcher(b *Bot, logger *slog.Logger) *trackedEventDispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	dbCtx, dbCancel := context.WithCancel(context.Background())
	return &trackedEventDispatcher{
		bot:           b,
		logger:        logger,
		inFlightSeqs:  make(map[int]int),
		drainDBCtx:    dbCtx,
		drainDBCancel: dbCancel,
		msgQueues:     make(map[snowflake.ID]*guildMsgQueue),
	}
}

// handlerDBContext returns a timeout context for message DB lookups that stays live during
// normal operation and WaitDrain, and is bounded by CloseAndWait's deadline once CloseAndWait starts.
func (d *trackedEventDispatcher) handlerDBContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	if d == nil || d.drainDBCtx == nil {
		return context.WithTimeout(context.Background(), timeout)
	}
	return context.WithTimeout(d.drainDBCtx, timeout)
}

func (d *trackedEventDispatcher) tryAcquire(seq int) bool {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return false
	}
	d.inFlight++
	if seq > 0 {
		d.inFlightSeqs[seq]++
	}
	if seq > d.lastAcceptedSeq {
		d.lastAcceptedSeq = seq
	}
	d.mu.Unlock()
	return true
}

func (d *trackedEventDispatcher) release(seq int) {
	d.mu.Lock()
	d.inFlight--
	if seq > 0 {
		if n := d.inFlightSeqs[seq] - 1; n <= 0 {
			delete(d.inFlightSeqs, seq)
		} else {
			d.inFlightSeqs[seq] = n
		}
	}
	if d.inFlight == 0 && d.closed && d.idleCh != nil {
		close(d.idleCh)
		d.idleCh = nil
	}
	d.mu.Unlock()
}

func (d *trackedEventDispatcher) recordSeq(seq int) {
	if seq <= 0 {
		return
	}
	d.mu.Lock()
	if !d.closed && seq > d.lastAcceptedSeq {
		d.lastAcceptedSeq = seq
	}
	d.mu.Unlock()
}

func (d *trackedEventDispatcher) OnEvent(event bot.Event) {
	switch e := event.(type) {
	case *events.GuildMessageCreate:
		if !d.tryAcquire(e.SequenceNumber()) {
			return
		}
		d.enqueueGuildMessage(e)
	case *events.GuildVoiceStateUpdate,
		*events.VoiceServerUpdate,
		*events.Ready,
		*events.Resumed,
		*events.GuildReady,
		*events.GuildJoin,
		*events.GuildUpdate,
		*events.GuildLeave:
		if !d.tryAcquire(event.SequenceNumber()) {
			return
		}
		d.enqueueStateEvent(event)
	case *events.ApplicationCommandInteractionCreate:
		d.recordSeq(e.SequenceNumber())
		d.goDetached(func() { d.bot.handleCommand(e) })
	case *events.ComponentInteractionCreate:
		d.recordSeq(e.SequenceNumber())
		d.goDetached(func() { d.bot.handleComponent(e) })
	case *events.ModalSubmitInteractionCreate:
		d.recordSeq(e.SequenceNumber())
		d.goDetached(func() { d.bot.handleModalSubmit(e) })
	case *events.AutocompleteInteractionCreate:
		d.recordSeq(e.SequenceNumber())
		d.goDetached(func() { d.bot.onAutocomplete(e) })
	default:
		if event != nil {
			d.recordSeq(event.SequenceNumber())
		}
	}
}

// BeginGuildRESTRecovery buffers incoming live MESSAGE_CREATE events for guildID until
// FinishGuildRESTRecovery merges them with REST-recovered messages in ascending snowflake order.
func (d *trackedEventDispatcher) BeginGuildRESTRecovery(guildID snowflake.ID) {
	if d == nil || guildID == 0 {
		return
	}
	d.msgMu.Lock()
	q := d.msgQueues[guildID]
	if q == nil {
		q = &guildMsgQueue{}
		d.msgQueues[guildID] = q
	}
	q.recoveringREST = true
	d.msgMu.Unlock()
}

// FinishGuildRESTRecovery waits for any single in-flight guild message to finish, passes all
// buffered live MESSAGE_CREATE events to mergeFn in exclusive per-guild order, releases their
// tracked sequence tokens, and resumes draining any live messages that arrived afterward.
func (d *trackedEventDispatcher) FinishGuildRESTRecovery(guildID snowflake.ID, mergeFn func(bufferedLive []*events.GuildMessageCreate)) {
	if d == nil || guildID == 0 {
		if mergeFn != nil {
			mergeFn(nil)
		}
		return
	}

	var (
		q    *guildMsgQueue
		live []*events.GuildMessageCreate
	)
	for {
		d.msgMu.Lock()
		q = d.msgQueues[guildID]
		if q == nil {
			q = &guildMsgQueue{}
			d.msgQueues[guildID] = q
		}
		if q.running {
			if q.idleCh == nil {
				q.idleCh = make(chan struct{})
			}
			waitCh := q.idleCh
			d.msgMu.Unlock()
			<-waitCh
			continue
		}
		q.running = true
		q.recoveringREST = false
		live = q.bufferedLive
		q.bufferedLive = nil
		d.msgMu.Unlock()
		break
	}

	defer func() {
		for _, ev := range live {
			if ev != nil {
				d.release(ev.SequenceNumber())
			}
		}
		d.msgMu.Lock()
		if q.remaining() > 0 {
			go d.drainGuildMessages(guildID, q)
		} else {
			q.running = false
			if q.idleCh != nil {
				close(q.idleCh)
				q.idleCh = nil
			}
			if !q.recoveringREST && len(q.bufferedLive) == 0 {
				delete(d.msgQueues, guildID)
			}
		}
		d.msgMu.Unlock()
	}()

	if mergeFn != nil {
		d.runRecovered(func() {
			mergeFn(live)
		})
	}
}

func (d *trackedEventDispatcher) enqueueGuildMessage(e *events.GuildMessageCreate) {
	gid := e.GuildID
	d.msgMu.Lock()
	q := d.msgQueues[gid]
	if q == nil {
		q = &guildMsgQueue{}
		d.msgQueues[gid] = q
	}
	if q.recoveringREST {
		q.bufferedLive = append(q.bufferedLive, e)
		d.msgMu.Unlock()
		return
	}
	q.items = append(q.items, e)
	if !q.running {
		q.running = true
		go d.drainGuildMessages(gid, q)
	}
	d.msgMu.Unlock()
}

func (d *trackedEventDispatcher) drainGuildMessages(gid snowflake.ID, q *guildMsgQueue) {
	for {
		d.msgMu.Lock()
		if q.remaining() == 0 {
			q.running = false
			if q.idleCh != nil {
				close(q.idleCh)
				q.idleCh = nil
			}
			if !q.recoveringREST && len(q.bufferedLive) == 0 {
				delete(d.msgQueues, gid)
			}
			d.msgMu.Unlock()
			return
		}
		ev := q.pop()
		d.msgMu.Unlock()

		seq := ev.SequenceNumber()
		d.runRecovered(func() {
			defer d.release(seq)
			d.bot.onGuildMessageCreate(ev)
		})
	}
}

func (d *trackedEventDispatcher) enqueueStateEvent(ev bot.Event) {
	d.stateMu.Lock()
	d.stateQueue.items = append(d.stateQueue.items, ev)
	if !d.stateQueue.running {
		d.stateQueue.running = true
		go d.drainStateEvents()
	}
	d.stateMu.Unlock()
}

func (d *trackedEventDispatcher) drainStateEvents() {
	for {
		d.stateMu.Lock()
		if d.stateQueue.remaining() == 0 {
			d.stateQueue.items = nil
			d.stateQueue.head = 0
			d.stateQueue.running = false
			d.stateMu.Unlock()
			return
		}
		ev := d.stateQueue.pop()
		d.stateMu.Unlock()

		seq := ev.SequenceNumber()
		d.runRecovered(func() {
			defer d.release(seq)
			switch e := ev.(type) {
			case *events.GuildVoiceStateUpdate:
				d.bot.onGuildVoiceStateUpdate(e)
			case *events.VoiceServerUpdate:
				d.bot.onVoiceServerUpdate(e)
			case *events.Ready:
				d.bot.onReady(e)
			case *events.Resumed:
				d.bot.onResumed(e)
			case *events.GuildReady:
				d.bot.onGuildReady(e)
			case *events.GuildJoin:
				d.bot.onGuildJoin(e)
			case *events.GuildUpdate:
				d.bot.onGuildUpdate(e)
			case *events.GuildLeave:
				d.bot.onGuildLeave(e)
			}
		})
	}
}

func (d *trackedEventDispatcher) goDetached(fn func()) {
	go d.runRecovered(fn)
}

func (d *trackedEventDispatcher) runRecovered(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			d.logger.Error("recovered panic in event handler",
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())),
			)
		}
	}()
	fn()
}

// CloseAndWait freezes acceptance of new tracked Gateway events, bounds in-flight handler DB
// lookups by ctx's deadline once CloseAndWait begins, and waits for all accepted events to finish.
// On timeout it returns min(inFlightSeq) - 1 (contiguous completed seq) instead of lastAcceptedSeq
// so any timed-out event is safely replayed on Gateway RESUME.
func (d *trackedEventDispatcher) CloseAndWait(ctx context.Context) (int, error) {
	if d == nil {
		return 0, nil
	}
	if ctx != nil && ctx.Done() != nil && d.drainDBCancel != nil {
		stop := context.AfterFunc(ctx, d.drainDBCancel)
		defer stop()
	}

	d.mu.Lock()
	d.closed = true
	lastSeq := d.lastAcceptedSeq
	if d.inFlight == 0 {
		d.mu.Unlock()
		return lastSeq, nil
	}
	if d.idleCh == nil {
		d.idleCh = make(chan struct{})
	}
	waitCh := d.idleCh
	d.mu.Unlock()

	select {
	case <-waitCh:
		return lastSeq, nil
	case <-ctx.Done():
		if d.drainDBCancel != nil {
			d.drainDBCancel()
		}
		d.mu.Lock()
		safeSeq := lastSeq
		if len(d.inFlightSeqs) > 0 {
			minInFlight := math.MaxInt
			for seq := range d.inFlightSeqs {
				if seq > 0 && seq < minInFlight {
					minInFlight = seq
				}
			}
			if minInFlight < math.MaxInt {
				candidate := max(0, minInFlight-1)
				if candidate < safeSeq {
					safeSeq = candidate
				}
			}
		}
		d.mu.Unlock()
		return safeSeq, ctx.Err()
	}
}
