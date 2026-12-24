package bot

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sync"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

type guildMsgQueue struct {
	items   []*events.GuildMessageCreate
	running bool
}

type orderedEventQueue struct {
	items   []bot.Event
	running bool
}

// trackedEventDispatcher is registered as a synchronous disgo EventListener (without
// bot.WithAsyncEventsEnabled) so it can:
//  1. Gate and track in-flight Gateway events atomically under d.mu (with CloseAndWait),
//     preventing sync.WaitGroup races and recording the exact lastAcceptedSeq persisted on shutdown.
//  2. Preserve strict FIFO arrival order for:
//     - per-guild MESSAGE_CREATE bursts during RESUME (d.msgQueues[guildID])
//     - all lifecycle & voice events (VOICE_STATE_UPDATE / VOICE_SERVER_UPDATE -> RESUMED,
//     and READY -> GUILD_CREATE) on a single ordered queue (d.stateQueue) without blocking reads.
//  3. Run interactive slash commands / components / modals / autocomplete concurrently.
type trackedEventDispatcher struct {
	bot    *Bot
	logger *slog.Logger

	mu              sync.Mutex
	inFlight        int
	closed          bool
	idleCh          chan struct{}
	lastAcceptedSeq int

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
	return &trackedEventDispatcher{
		bot:       b,
		logger:    logger,
		msgQueues: make(map[snowflake.ID]*guildMsgQueue),
	}
}

func (d *trackedEventDispatcher) tryAcquire(seq int) bool {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return false
	}
	d.inFlight++
	if seq > d.lastAcceptedSeq {
		d.lastAcceptedSeq = seq
	}
	d.mu.Unlock()
	return true
}

func (d *trackedEventDispatcher) release() {
	d.mu.Lock()
	d.inFlight--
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

func (d *trackedEventDispatcher) enqueueGuildMessage(e *events.GuildMessageCreate) {
	gid := e.GuildID
	d.msgMu.Lock()
	q := d.msgQueues[gid]
	if q == nil {
		q = &guildMsgQueue{}
		d.msgQueues[gid] = q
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
		if len(q.items) == 0 {
			q.running = false
			delete(d.msgQueues, gid)
			d.msgMu.Unlock()
			return
		}
		ev := q.items[0]
		q.items[0] = nil
		q.items = q.items[1:]
		d.msgMu.Unlock()

		d.runRecovered(func() {
			defer d.release()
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
		if len(d.stateQueue.items) == 0 {
			d.stateQueue.items = nil // release backing array when idle
			d.stateQueue.running = false
			d.stateMu.Unlock()
			return
		}
		ev := d.stateQueue.items[0]
		d.stateQueue.items[0] = nil
		d.stateQueue.items = d.stateQueue.items[1:]
		d.stateMu.Unlock()

		d.runRecovered(func() {
			defer d.release()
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

// CloseAndWait freezes acceptance of new tracked Gateway events, waits for all already-accepted
// events to finish processing (or ctx expiry), and returns the highest accepted sequence number
// so handoff persistence never advances past an unqueued in-flight event.
func (d *trackedEventDispatcher) CloseAndWait(ctx context.Context) (int, error) {
	if d == nil {
		return 0, nil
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
		return lastSeq, ctx.Err()
	}
}
