package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWorkerActivityAndRetryClassifiers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	var act workerActivity
	if !act.isIdleFor(clock, time.Minute) || act.isBusy() || act.inFlightCount() != 0 {
		t.Fatal("fresh workerActivity must be idle and not busy")
	}

	done1 := act.begin(clock, true)
	done2 := act.begin(clock, false)
	if act.inFlightCount() != 2 || !act.isBusy() || act.isIdleFor(clock, 0) {
		t.Fatalf("unexpected active state: inFlight=%d busy=%v", act.inFlightCount(), act.isBusy())
	}
	done1()
	if act.inFlightCount() != 1 || act.isBusy() || act.isIdleFor(clock, 0) {
		t.Fatalf("after synth done: inFlight=%d busy=%v", act.inFlightCount(), act.isBusy())
	}
	done2()
	if act.isIdleFor(clock, 10*time.Second) {
		t.Fatal("must not be idle for 10s immediately after completion")
	}
	now = now.Add(10 * time.Second)
	if !act.isIdleFor(clock, 10*time.Second) {
		t.Fatal("expected idle once 10s elapsed")
	}

	// Retry classifiers: embedded vs remote semantics.
	if isEmbeddedRetryable(nil) || isRemoteRetryable(nil) {
		t.Fatal("nil error must not be retryable")
	}
	if !isEmbeddedRetryable(&udsHTTPError{status: http.StatusServiceUnavailable, body: `{"error":"worker_draining"}`}) {
		t.Fatal("embedded worker_draining 503 must be retryable")
	}
	if isEmbeddedRetryable(&udsHTTPError{status: http.StatusServiceUnavailable, body: `{"error":"overloaded"}`}) {
		t.Fatal("embedded non-draining 503 must not be treated as draining retryable")
	}
	if !isEmbeddedRetryable(&udsTransportError{op: "tts", err: io.ErrUnexpectedEOF}) {
		t.Fatal("embedded transport unexpected EOF must be retryable")
	}
	for _, st := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		if !isRemoteRetryable(&udsHTTPError{status: st}) {
			t.Errorf("remote HTTP %d must be retryable", st)
		}
	}
	if isRemoteRetryable(&udsHTTPError{status: http.StatusBadRequest}) {
		t.Fatal("remote HTTP 400 must not be retryable")
	}
	if !isRemoteRetryable(&udsTransportError{op: "tts", err: errors.New("dial reset")}) {
		t.Fatal("remote transport error must be retryable")
	}
}

func TestPostUDSTTSStreamBE16AndLE32FramingBounds(t *testing.T) {
	t.Parallel()

	encodeBE16 := func(pkts ...[]byte) []byte {
		var buf bytes.Buffer
		for _, p := range pkts {
			var h [2]byte
			binary.BigEndian.PutUint16(h[:], uint16(len(p)))
			buf.Write(h[:])
			buf.Write(p)
		}
		return buf.Bytes()
	}

	var (
		ct   string
		body []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	// 1. Valid BE16 application/x-opus-framed stream decodes all packets cleanly.
	ct = "application/x-opus-framed"
	body = encodeBE16([]byte{0x78, 0x01}, []byte{0x78, 0x02, 0x03})
	var got [][]byte
	_, _, emitted, err := postUDSTTSStream(context.Background(), srv.Client(), srv.URL, "tts", map[string]string{"text": "hi"}, ct, nil, nil, func(pkt []byte) error {
		got = append(got, append([]byte(nil), pkt...))
		return nil
	})
	if err != nil || !emitted || len(got) != 2 || !bytes.Equal(got[1], []byte{0x78, 0x02, 0x03}) {
		t.Fatalf("valid BE16 stream failed: emitted=%v got=%x err=%v", emitted, got, err)
	}

	// 2. BE16 zero-length packet, oversized (>maxOpusPacketBytes), and truncated payload all error.
	badBE16 := [][]byte{
		{0x00, 0x00},                           // pktLen == 0
		{0xFF, 0xFF},                           // pktLen == 65535 > maxOpusPacketBytes
		append(encodeBE16([]byte{0x01}), 0x00), // truncated 2-byte prefix after frame 1
		append(encodeBE16([]byte{0x01}), 0x00, 5, 0xAA), // truncated payload after frame 1
		nil, // empty stream
	}
	for i, raw := range badBE16 {
		body = raw
		if _, _, _, err := postUDSTTSStream(context.Background(), srv.Client(), srv.URL, "tts", nil, ct, nil, nil, func([]byte) error { return nil }); err == nil {
			t.Errorf("badBE16[%d]: expected error, got nil", i)
		}
	}

	// 3. LE32 invalid packet length and truncated header/payload rejected.
	ct = "application/x-length-prefixed-opus"
	body = []byte{0xFF, 0xFF, 0x00, 0x00} // 65535 > maxOpusPacketBytes
	if _, _, _, err := postUDSTTSStream(context.Background(), srv.Client(), srv.URL, "tts", nil, ct, nil, nil, func([]byte) error { return nil }); err == nil {
		t.Fatal("expected oversize LE32 packet length rejected")
	}
}
