package speech

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	opusBodyInitialCap = 64 * 1024
	opusBodyMaxPoolCap = 256 * 1024
)

var opusBodyBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, opusBodyInitialCap))
	},
}

var udsStreamReaderPool = sync.Pool{
	New: func() any {
		return bufio.NewReaderSize(nil, 8*1024)
	},
}

var errOpusBodyTooLarge = errors.New("voicevox /v1/tts response exceeded 8 MiB limit")

// workerActivity tracks in-flight worker requests and last activity timestamp
// across TTS providers so idle eviction never interrupts active calls.
type workerActivity struct {
	mu            sync.Mutex
	inFlight      int
	synthInFlight int
	lastActivity  time.Time
}

func (a *workerActivity) begin(nowFn func() time.Time, synth bool) func() {
	now := nowFn()
	a.mu.Lock()
	a.inFlight++
	if synth {
		a.synthInFlight++
	}
	a.lastActivity = now
	a.mu.Unlock()
	return func() {
		doneAt := nowFn()
		a.mu.Lock()
		if a.inFlight > 0 {
			a.inFlight--
		}
		if synth && a.synthInFlight > 0 {
			a.synthInFlight--
		}
		a.lastActivity = doneAt
		a.mu.Unlock()
	}
}

func (a *workerActivity) inFlightCount() int {
	a.mu.Lock()
	n := a.inFlight
	a.mu.Unlock()
	return n
}

func (a *workerActivity) isBusy() bool {
	a.mu.Lock()
	busy := a.synthInFlight > 0
	a.mu.Unlock()
	return busy
}

func (a *workerActivity) isIdleFor(nowFn func() time.Time, minIdle time.Duration) bool {
	a.mu.Lock()
	idle := a.inFlight == 0 && (minIdle <= 0 || a.lastActivity.IsZero() || nowFn().Sub(a.lastActivity) >= minIdle)
	a.mu.Unlock()
	return idle
}

type udsTransportError struct {
	op  string
	err error
}

func (e *udsTransportError) Error() string {
	return fmt.Sprintf("%s: %v", e.op, e.err)
}

func (e *udsTransportError) Unwrap() error {
	return e.err
}

type udsHTTPError struct {
	op     string
	status int
	body   string
}

func (e *udsHTTPError) Error() string {
	return fmt.Sprintf("%s HTTP %d: %s", e.op, e.status, e.body)
}

func drainAndCloseBody(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 64*1024))
	_ = body.Close()
}

func readHTTPError(op string, resp *http.Response) *udsHTTPError {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	return &udsHTTPError{
		op:     op,
		status: resp.StatusCode,
		body:   strings.TrimSpace(string(body)),
	}
}

func newJSONRequest(
	ctx context.Context,
	method string,
	endpointURL string,
	op string,
	payload any,
	accept string,
	applyAuth func(*http.Request),
) (*http.Request, error) {
	var body io.Reader
	if payload != nil {
		bodyBytes, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal %s: %w", op, err)
		}
		body = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpointURL, body)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if applyAuth != nil {
		applyAuth(req)
	}
	return req, nil
}

func isEmbeddedRetryable(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *udsHTTPError
	if errors.As(err, &httpErr) {
		return httpErr.status == http.StatusServiceUnavailable && strings.Contains(httpErr.body, "worker_draining")
	}
	var trErr *udsTransportError
	if errors.As(err, &trErr) {
		return errors.Is(trErr.err, io.EOF) ||
			errors.Is(trErr.err, io.ErrUnexpectedEOF) ||
			isSocketRetryableErrno(trErr.err)
	}
	return false
}

func isRemoteRetryable(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *udsHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.status {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		default:
			return false
		}
	}
	var trErr *udsTransportError
	return errors.As(err, &trErr)
}

func postUDSTTS(
	ctx context.Context,
	client *http.Client,
	endpointURL string,
	op string,
	payload any,
	accept string,
	applyAuth func(*http.Request),
) ([]byte, http.Header, http.Header, error) {
	req, err := newJSONRequest(ctx, http.MethodPost, endpointURL, op, payload, accept, applyAuth)
	if err != nil {
		return nil, nil, nil, err
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, nil, &udsTransportError{op: op, err: err}
	}
	defer drainAndCloseBody(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, nil, nil, readHTTPError(op, resp)
	}

	trailerAudioDeclared := trailerDeclaresHeader(resp.Header, resp.Trailer, "X-VV-Audio-Ms")
	opusBlob, err := readAndNormalizeOpusBody(resp.Body, resp.ContentLength, resp.Header.Get("Content-Type"), maxSynthesisOpusBytes, op)
	if err != nil {
		return nil, nil, nil, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if trailerAudioDeclared && strings.TrimSpace(resp.Trailer.Get("X-VV-Audio-Ms")) == "" {
		return nil, nil, nil, fmt.Errorf("%s: %w (missing X-VV-Audio-Ms trailer)", op, io.ErrUnexpectedEOF)
	}
	return opusBlob, resp.Header, resp.Trailer, nil
}

func trailerDeclaresHeader(h, tr http.Header, key string) bool {
	canon := http.CanonicalHeaderKey(key)
	if _, ok := tr[canon]; ok {
		return true
	}
	for _, raw := range h.Values("Trailer") {
		for _, part := range strings.Split(raw, ",") {
			if strings.EqualFold(strings.TrimSpace(part), key) {
				return true
			}
		}
	}
	return false
}

// postUDSTTSStream sends a POST request to a TTS /v1/tts endpoint and streams each raw Opus packet
// payload to onFrame as soon as it arrives over HTTP chunked encoding.
// Unlike postUDSTTS, it intentionally never calls drainAndCloseBody on resp.Body so canceling a
// stream mid-synthesis closes the connection immediately rather than waiting for remaining slices.
func postUDSTTSStream(
	ctx context.Context,
	client *http.Client,
	endpointURL string,
	op string,
	payload any,
	accept string,
	applyAuth func(*http.Request),
	onHeader func(http.Header),
	onFrame func(pkt []byte) error,
) (http.Header, http.Header, bool, error) {
	req, err := newJSONRequest(ctx, http.MethodPost, endpointURL, op, payload, accept, applyAuth)
	if err != nil {
		return nil, nil, false, err
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, false, &udsTransportError{op: op, err: err}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, nil, false, readHTTPError(op, resp)
	}

	if resp.ContentLength > maxSynthesisOpusBytes {
		return resp.Header, resp.Trailer, false, errOpusBodyTooLarge
	}
	if onHeader != nil {
		onHeader(resp.Header)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isBE16 := strings.Contains(ct, "application/x-opus-framed")
	trailerAudioDeclared := trailerDeclaresHeader(resp.Header, resp.Trailer, "X-VV-Audio-Ms")

	br := udsStreamReaderPool.Get().(*bufio.Reader)
	br.Reset(resp.Body)
	defer func() {
		br.Reset(nil)
		udsStreamReaderPool.Put(br)
	}()
	var (
		hdrBuf         [4]byte
		pktBuf         = make([]byte, 512)
		emitted        int
		totalLE32Bytes int64
	)
	hdrSize := 4
	if isBE16 {
		hdrSize = 2
	}

	for {
		_, err := io.ReadFull(br, hdrBuf[:hdrSize])
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if errors.Is(err, io.ErrUnexpectedEOF) && emitted > 0 {
				if isBE16 {
					return resp.Header, resp.Trailer, true, fmt.Errorf("opus-framed: truncated 2-byte length prefix: %w", io.ErrUnexpectedEOF)
				}
				return resp.Header, resp.Trailer, true, fmt.Errorf("length-prefixed-opus: truncated 4-byte length prefix: %w", io.ErrUnexpectedEOF)
			}
			return resp.Header, resp.Trailer, emitted > 0, &udsTransportError{op: op, err: fmt.Errorf("read /v1/tts body: %w", err)}
		}

		var pktLen int
		if isBE16 {
			pktLen = int(binary.BigEndian.Uint16(hdrBuf[:2]))
		} else {
			pktLen = int(binary.LittleEndian.Uint32(hdrBuf[:4]))
		}
		if pktLen <= 0 || pktLen > maxOpusPacketBytes {
			if isBE16 {
				return resp.Header, resp.Trailer, emitted > 0, fmt.Errorf("opus-framed: invalid packet length %d", pktLen)
			}
			return resp.Header, resp.Trailer, emitted > 0, fmt.Errorf("length-prefixed-opus: invalid packet length %d", pktLen)
		}
		if totalLE32Bytes+4+int64(pktLen) > maxSynthesisOpusBytes {
			return resp.Header, resp.Trailer, emitted > 0, errOpusBodyTooLarge
		}
		if pktLen > cap(pktBuf) {
			pktBuf = make([]byte, pktLen)
		}
		pkt := pktBuf[:pktLen]
		if _, err := io.ReadFull(br, pkt); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				if emitted > 0 {
					if isBE16 {
						return resp.Header, resp.Trailer, true, fmt.Errorf("opus-framed: truncated packet payload: %w", io.ErrUnexpectedEOF)
					}
					return resp.Header, resp.Trailer, true, fmt.Errorf("length-prefixed-opus: truncated packet payload: %w", io.ErrUnexpectedEOF)
				}
				return resp.Header, resp.Trailer, false, &udsTransportError{op: op, err: fmt.Errorf("read /v1/tts body: %w", io.ErrUnexpectedEOF)}
			}
			return resp.Header, resp.Trailer, emitted > 0, &udsTransportError{op: op, err: fmt.Errorf("read /v1/tts body: %w", err)}
		}

		if err := onFrame(pkt); err != nil {
			return resp.Header, resp.Trailer, emitted > 0, err
		}
		emitted++
		totalLE32Bytes += 4 + int64(pktLen)
	}

	if emitted == 0 {
		return resp.Header, resp.Trailer, false, errors.New("voicevox /v1/tts returned empty opus stream")
	}
	// If the server declared X-VV-Audio-Ms as an HTTP trailer (multi-slice streaming response),
	// verify the trailer arrived on clean EOF so proxy-stripped mid-stream aborts never pollute cache.
	if trailerAudioDeclared && strings.TrimSpace(resp.Trailer.Get("X-VV-Audio-Ms")) == "" {
		return resp.Header, resp.Trailer, true, fmt.Errorf("%s: %w (missing X-VV-Audio-Ms trailer)", op, io.ErrUnexpectedEOF)
	}

	return resp.Header, resp.Trailer, true, nil
}

// readPooledOpusBody reads up to maxBytes into a pooled bytes.Buffer and returns the underlying
// buffer (which the caller must either hand off when buf.Cap() > opusBodyMaxPoolCap or clone and
// release via releasePooledOpusBuf).
func readPooledOpusBody(body io.Reader, maxBytes int64) (*bytes.Buffer, error) {
	buf := opusBodyBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	if _, err := buf.ReadFrom(io.LimitReader(body, maxBytes+1)); err != nil {
		releasePooledOpusBuf(buf)
		return nil, fmt.Errorf("read /v1/tts body: %w", err)
	}
	if int64(buf.Len()) > maxBytes {
		releasePooledOpusBuf(buf)
		return nil, errOpusBodyTooLarge
	}
	return buf, nil
}

func releasePooledOpusBuf(buf *bytes.Buffer) {
	if buf.Cap() <= opusBodyMaxPoolCap {
		buf.Reset()
		opusBodyBufPool.Put(buf)
	}
}

func detachPooledOpusBuf(buf *bytes.Buffer) []byte {
	raw := buf.Bytes()
	if buf.Cap() > opusBodyMaxPoolCap {
		// Oversized buffer is not returned to opusBodyBufPool, so hand off ownership without copying.
		return raw[:len(raw):len(raw)]
	}
	out := bytes.Clone(raw)
	buf.Reset()
	opusBodyBufPool.Put(buf)
	return out
}

func readBoundedOpusBody(body io.Reader, contentLength, maxBytes int64) ([]byte, error) {
	if contentLength > maxBytes {
		return nil, errOpusBodyTooLarge
	}
	if contentLength > 0 {
		buf := make([]byte, int(contentLength))
		if _, err := io.ReadFull(body, buf); err != nil {
			return nil, fmt.Errorf("read /v1/tts body: %w", err)
		}
		var extra [1]byte
		n, extraErr := body.Read(extra[:])
		if n == 0 && (extraErr == nil || errors.Is(extraErr, io.EOF)) {
			return buf, nil
		}
		if n > 0 {
			if int64(len(buf))+int64(n) > maxBytes {
				return nil, errOpusBodyTooLarge
			}
			buf = append(buf, extra[:n]...)
			if extraErr == nil {
				remMax := maxBytes - int64(len(buf))
				tail, err := io.ReadAll(io.LimitReader(body, remMax+1))
				if err != nil {
					return nil, fmt.Errorf("read /v1/tts body: %w", err)
				}
				if int64(len(tail)) > remMax {
					return nil, errOpusBodyTooLarge
				}
				buf = append(buf, tail...)
			}
		}
		if extraErr != nil && !errors.Is(extraErr, io.EOF) {
			return nil, fmt.Errorf("read /v1/tts body: %w", extraErr)
		}
		return buf, nil
	}

	buf, err := readPooledOpusBody(body, maxBytes)
	if err != nil {
		return nil, err
	}
	return detachPooledOpusBuf(buf), nil
}

func readAndNormalizeOpusBody(body io.Reader, contentLength int64, contentType string, maxBytes int64, op string) ([]byte, error) {
	if contentLength > maxBytes {
		return nil, errOpusBodyTooLarge
	}
	if contentLength > 0 {
		raw, err := readBoundedOpusBody(body, contentLength, maxBytes)
		if err != nil {
			if !errors.Is(err, errOpusBodyTooLarge) {
				return nil, &udsTransportError{op: op, err: err}
			}
			return nil, err
		}
		return normalizeOpusResponse(contentType, raw)
	}

	buf, err := readPooledOpusBody(body, maxBytes)
	if err != nil {
		if !errors.Is(err, errOpusBodyTooLarge) {
			return nil, &udsTransportError{op: op, err: err}
		}
		return nil, err
	}
	raw := buf.Bytes()
	if len(raw) == 0 {
		releasePooledOpusBuf(buf)
		return nil, errors.New("voicevox /v1/tts returned empty opus stream")
	}
	if strings.Contains(strings.ToLower(contentType), "application/x-opus-framed") {
		out, normErr := transcodeBE16OpusToLE32(raw)
		releasePooledOpusBuf(buf)
		return out, normErr
	}
	if normErr := validateLE32OpusStream(raw); normErr != nil {
		releasePooledOpusBuf(buf)
		return nil, normErr
	}
	return detachPooledOpusBuf(buf), nil
}

func normalizeOpusResponse(contentType string, raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, errors.New("voicevox /v1/tts returned empty opus stream")
	}
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "application/x-opus-framed") {
		return transcodeBE16OpusToLE32(raw)
	}
	if err := validateLE32OpusStream(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func transcodeBE16OpusToLE32(raw []byte) ([]byte, error) {
	var out bytes.Buffer
	out.Grow(len(raw) + max(64, len(raw)/16))
	var hdr [4]byte

	offset := 0
	frames := 0
	for offset < len(raw) {
		if offset+2 > len(raw) {
			return nil, errors.New("opus-framed: truncated 2-byte length prefix")
		}
		pktLen := int(binary.BigEndian.Uint16(raw[offset : offset+2]))
		offset += 2
		if pktLen <= 0 || pktLen > maxOpusPacketBytes {
			return nil, fmt.Errorf("opus-framed: invalid packet length %d", pktLen)
		}
		if offset+pktLen > len(raw) {
			return nil, errors.New("opus-framed: truncated packet payload")
		}
		binary.LittleEndian.PutUint32(hdr[:], uint32(pktLen))
		out.Write(hdr[:])
		out.Write(raw[offset : offset+pktLen])
		offset += pktLen
		frames++
	}
	if frames == 0 {
		return nil, errors.New("opus-framed: stream contains no frames")
	}
	return out.Bytes(), nil
}

func validateLE32OpusStream(raw []byte) error {
	offset := 0
	frames := 0
	for offset < len(raw) {
		if offset+4 > len(raw) {
			return errors.New("length-prefixed-opus: truncated 4-byte length prefix")
		}
		pktLen := int(binary.LittleEndian.Uint32(raw[offset : offset+4]))
		offset += 4
		if pktLen <= 0 || pktLen > maxOpusPacketBytes {
			return fmt.Errorf("length-prefixed-opus: invalid packet length %d", pktLen)
		}
		if offset+pktLen > len(raw) {
			return errors.New("length-prefixed-opus: truncated packet payload")
		}
		offset += pktLen
		frames++
	}
	if frames == 0 {
		return errors.New("length-prefixed-opus: stream contains no frames")
	}
	return nil
}
