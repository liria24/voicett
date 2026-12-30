package speech

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWakeupGateDecoupledCallerCancelAndV1TTS503Recovery(t *testing.T) {
	t.Parallel()
	var versionCalls atomic.Int32
	var ttsMode atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			if versionCalls.Add(1) == 1 {
				time.Sleep(40 * time.Millisecond)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/tts":
			if ttsMode.CompareAndSwap(1, 0) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("sleeping"))
				return
			}
			w.Header().Set("Content-Type", "application/x-length-prefixed-opus")
			_, _ = w.Write(makeDummyOpusLE32(1))
		}
	}))
	defer srv.Close()

	gate := NewWakeupGate(srv.URL, nil, WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, time.Second))
	ctx1, cancel1 := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel1()
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()

	errCh1 := make(chan error, 1)
	errCh2 := make(chan error, 1)
	go func() { errCh1 <- gate.EnsureAwake(ctx1) }()
	go func() { errCh2 <- gate.EnsureAwake(ctx2) }()

	if err1 := <-errCh1; !errors.Is(err1, context.DeadlineExceeded) {
		t.Fatalf("expected caller 1 deadline exceeded, got %v", err1)
	}
	if err2 := <-errCh2; err2 != nil {
		t.Fatalf("expected caller 2 to succeed despite caller 1 cancellation, got %v", err2)
	}

	vv := NewVoicevoxClient(srv.URL, gate, nil)
	ttsMode.Store(1)
	if _, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{Text: "テスト", StyleID: 3, SpeedScale: 1.0, VolumePercent: 100}); err != nil {
		t.Fatalf("expected /v1/tts 503 recovery, got %v", err)
	}
}

func TestWakeupGateRefCountCancelsWhenAllWaitersLeave(t *testing.T) {
	t.Parallel()
	var blocking atomic.Bool
	blocking.Store(true)
	var versionAttempts atomic.Int32
	probeStarted := make(chan struct{}, 4)
	probeCanceled := make(chan struct{})
	var closeCancelOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		versionAttempts.Add(1)
		if blocking.Load() {
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			closeCancelOnce.Do(func() { close(probeCanceled) })
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`"0.17.1"`))
	}))
	defer srv.Close()

	gate := NewWakeupGate(srv.URL, nil, WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, 5*time.Second))
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	errCh2 := make(chan error, 1)
	go func() { errCh1 <- gate.EnsureAwake(ctx1) }()
	go func() { errCh2 <- gate.EnsureAwake(ctx2) }()

	<-probeStarted
	cancel1()
	if err1 := <-errCh1; !errors.Is(err1, context.Canceled) {
		t.Fatalf("expected caller 1 context.Canceled, got %v", err1)
	}
	select {
	case <-probeCanceled:
		t.Fatal("shared probe must NOT cancel while caller 2 is still waiting")
	case <-time.After(30 * time.Millisecond):
	}
	cancel2()
	if err2 := <-errCh2; !errors.Is(err2, context.Canceled) {
		t.Fatalf("expected caller 2 context.Canceled, got %v", err2)
	}
	select {
	case <-probeCanceled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected shared probeCtx cancelled promptly when all waiters left")
	}
	blocking.Store(false)
	ctx3, cancel3 := context.WithTimeout(context.Background(), time.Second)
	defer cancel3()
	if err := gate.EnsureAwake(ctx3); err != nil {
		t.Fatalf("expected fresh flight to succeed, got %v", err)
	}
}
