package speech

import (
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

var errOpusBodyTooLarge = errors.New("voicevox /v1/tts response exceeded 8 MiB limit")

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
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("marshal %s: %w", op, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if applyAuth != nil {
		applyAuth(req)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, nil, &udsTransportError{op: op, err: err}
	}
	defer drainAndCloseBody(resp.Body)

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, nil, nil, &udsHTTPError{
			op:     op,
			status: resp.StatusCode,
			body:   strings.TrimSpace(string(body)),
		}
	}

	opusBlob, err := readAndNormalizeOpusBody(resp.Body, resp.ContentLength, resp.Header.Get("Content-Type"), maxSynthesisOpusBytes, op)
	if err != nil {
		return nil, nil, nil, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return opusBlob, resp.Header, resp.Trailer, nil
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

	buf := opusBodyBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	_, err := buf.ReadFrom(io.LimitReader(body, maxBytes+1))
	if err != nil {
		if buf.Cap() <= opusBodyMaxPoolCap {
			buf.Reset()
			opusBodyBufPool.Put(buf)
		}
		return nil, fmt.Errorf("read /v1/tts body: %w", err)
	}
	if int64(buf.Len()) > maxBytes {
		if buf.Cap() <= opusBodyMaxPoolCap {
			buf.Reset()
			opusBodyBufPool.Put(buf)
		}
		return nil, errOpusBodyTooLarge
	}
	if buf.Cap() > opusBodyMaxPoolCap {
		// Oversized buffer is not returned to opusBodyBufPool, so hand off ownership without copying.
		raw := buf.Bytes()
		return raw[:len(raw):len(raw)], nil
	}
	out := bytes.Clone(buf.Bytes())
	buf.Reset()
	opusBodyBufPool.Put(buf)
	return out, nil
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

	buf := opusBodyBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	releaseBuf := func() {
		if buf.Cap() <= opusBodyMaxPoolCap {
			buf.Reset()
			opusBodyBufPool.Put(buf)
		}
	}
	_, err := buf.ReadFrom(io.LimitReader(body, maxBytes+1))
	if err != nil {
		releaseBuf()
		return nil, &udsTransportError{op: op, err: fmt.Errorf("read /v1/tts body: %w", err)}
	}
	if int64(buf.Len()) > maxBytes {
		releaseBuf()
		return nil, errOpusBodyTooLarge
	}
	raw := buf.Bytes()
	if len(raw) == 0 {
		releaseBuf()
		return nil, errors.New("voicevox /v1/tts returned empty opus stream")
	}
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "application/x-opus-framed") {
		out, normErr := transcodeBE16OpusToLE32(raw)
		releaseBuf()
		return out, normErr
	}
	if normErr := validateLE32OpusStream(raw); normErr != nil {
		releaseBuf()
		return nil, normErr
	}
	if buf.Cap() > opusBodyMaxPoolCap {
		return raw[:len(raw):len(raw)], nil
	}
	out := bytes.Clone(raw)
	buf.Reset()
	opusBodyBufPool.Put(buf)
	return out, nil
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
