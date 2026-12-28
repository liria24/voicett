package main

import (
	"errors"
	"sync"
	"time"
)

const defaultBurstSlotIdleTTL = 30 * time.Second

type pooledSlot[T any] struct {
	val      T
	lastUsed time.Time
}

// lazySlotPool manages 1 primary synthesis slot plus up to maxSlots-1 lazily allocated
// burst slots that automatically shrink back to 1 after burstIdleTTL of inactivity.
// Zero extra memory or timers are held when only the primary slot exists.
type lazySlotPool[T any] struct {
	maxSlots     int
	burstIdleTTL time.Duration
	createFn     func() (T, error)
	closeFn      func(T)
	unloadFn     func(T)
	nowFn        func() time.Time

	mu         sync.Mutex
	cond       *sync.Cond
	closed     bool
	totalSlots int
	inFlight   int
	unloadGen  uint64
	idle       []pooledSlot[T]
	reapTimer  *time.Timer
	reapGen    uint64
}

func newLazySlotPool[T any](
	maxSlots int,
	burstIdleTTL time.Duration,
	createFn func() (T, error),
	closeFn func(T),
	unloadFn func(T),
) (*lazySlotPool[T], error) {
	if maxSlots < 1 {
		maxSlots = 1
	}
	if maxSlots > 8 {
		maxSlots = 8
	}
	if burstIdleTTL <= 0 {
		burstIdleTTL = defaultBurstSlotIdleTTL
	}
	first, err := createFn()
	if err != nil {
		return nil, err
	}
	p := &lazySlotPool[T]{
		maxSlots:     maxSlots,
		burstIdleTTL: burstIdleTTL,
		createFn:     createFn,
		closeFn:      closeFn,
		unloadFn:     unloadFn,
		nowFn:        time.Now,
		totalSlots:   1,
		idle: []pooledSlot[T]{
			{val: first, lastUsed: time.Now()},
		},
	}
	p.cond = sync.NewCond(&p.mu)
	return p, nil
}

func (p *lazySlotPool[T]) Acquire(prefer func(T) bool) (T, uint64, error) {
	var zero T
	p.mu.Lock()
	for {
		if p.closed {
			p.mu.Unlock()
			return zero, 0, errors.New("engine is closed")
		}
		if len(p.idle) > 0 {
			pick := len(p.idle) - 1 // MRU by default
			if prefer != nil {
				for i := len(p.idle) - 1; i >= 0; i-- {
					if prefer(p.idle[i].val) {
						pick = i
						break
					}
				}
			}
			slot := p.idle[pick].val
			lastIdx := len(p.idle) - 1
			p.idle[pick] = p.idle[lastIdx]
			p.idle[lastIdx] = pooledSlot[T]{}
			p.idle = p.idle[:lastIdx]
			p.inFlight++
			gen := p.unloadGen
			p.mu.Unlock()
			return slot, gen, nil
		}
		if p.totalSlots < p.maxSlots {
			p.totalSlots++
			p.inFlight++
			gen := p.unloadGen
			p.mu.Unlock()

			created, err := p.createFn()
			if err != nil {
				p.mu.Lock()
				p.totalSlots--
				p.inFlight--
				p.cond.Broadcast()
				p.mu.Unlock()
				return zero, 0, err
			}
			return created, gen, nil
		}
		p.cond.Wait()
	}
}

func (p *lazySlotPool[T]) Release(slot T, acquiredUnloadGen uint64) {
	p.mu.Lock()
	if p.closed {
		p.inFlight--
		p.totalSlots--
		p.cond.Broadcast()
		p.mu.Unlock()
		if p.closeFn != nil {
			p.closeFn(slot)
		}
		return
	}
	needsUnload := p.unloadGen != acquiredUnloadGen
	p.mu.Unlock()

	if needsUnload && p.unloadFn != nil {
		p.unloadFn(slot)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		p.inFlight--
		p.totalSlots--
		p.cond.Broadcast()
		go func(v T) {
			if p.closeFn != nil {
				p.closeFn(v)
			}
		}(slot)
		return
	}
	p.inFlight--
	p.idle = append(p.idle, pooledSlot[T]{val: slot, lastUsed: p.nowFn()})
	p.scheduleReapLocked()
	p.cond.Signal()
}

func (p *lazySlotPool[T]) scheduleReapLocked() {
	if p.closed || len(p.idle) <= 1 {
		p.stopReapTimerLocked()
		return
	}
	if p.reapTimer != nil {
		return
	}
	p.reapGen++
	gen := p.reapGen
	p.reapTimer = time.AfterFunc(p.burstIdleTTL, func() {
		p.reapIdleBurstSlots(gen)
	})
}

func (p *lazySlotPool[T]) stopReapTimerLocked() {
	p.reapGen++
	if p.reapTimer != nil {
		p.reapTimer.Stop()
		p.reapTimer = nil
	}
}

func (p *lazySlotPool[T]) reapIdleBurstSlots(gen uint64) {
	var toClose []T

	p.mu.Lock()
	if p.closed || p.reapGen != gen {
		p.mu.Unlock()
		return
	}
	p.reapTimer = nil
	if len(p.idle) <= 1 {
		p.mu.Unlock()
		return
	}
	now := p.nowFn()
	// Retain the newest slot (at least 1 primary slot always stays warm while worker runs).
	keep := make([]pooledSlot[T], 0, len(p.idle))
	for i, s := range p.idle {
		isNewest := i == len(p.idle)-1
		if !isNewest && now.Sub(s.lastUsed) >= p.burstIdleTTL {
			toClose = append(toClose, s.val)
			p.totalSlots--
			continue
		}
		keep = append(keep, s)
	}
	p.idle = keep
	if len(p.idle) > 1 {
		p.scheduleReapLocked()
	}
	p.mu.Unlock()

	if p.closeFn != nil {
		for _, v := range toClose {
			p.closeFn(v)
		}
	}
}

func (p *lazySlotPool[T]) UnloadAll() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.unloadGen++
	if p.unloadFn != nil {
		for _, s := range p.idle {
			p.unloadFn(s.val)
		}
	}
	p.mu.Unlock()
}

func (p *lazySlotPool[T]) ForEachIdle(fn func(T)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.idle {
		fn(s.val)
	}
}

func (p *lazySlotPool[T]) Stats() (total, idle, inFlight int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.totalSlots, len(p.idle), p.inFlight
}

func (p *lazySlotPool[T]) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.stopReapTimerLocked()
	p.cond.Broadcast()
	for p.inFlight > 0 {
		p.cond.Wait()
	}
	toClose := make([]T, 0, len(p.idle))
	for _, s := range p.idle {
		toClose = append(toClose, s.val)
	}
	p.idle = nil
	p.totalSlots = 0
	p.mu.Unlock()

	if p.closeFn != nil {
		for _, v := range toClose {
			p.closeFn(v)
		}
	}
}
