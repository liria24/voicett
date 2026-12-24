package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

var (
	jsonBufPool = sync.Pool{
		New: func() any {
			return bytes.NewBuffer(make([]byte, 0, 4096))
		},
	}
	gzipBufPool = sync.Pool{
		New: func() any {
			return bytes.NewBuffer(make([]byte, 0, 2048))
		},
	}
	gzipWriterPool = sync.Pool{
		New: func() any {
			w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
			return w
		},
	}
)

func marshalJSONBytes(v any) ([]byte, error) {
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	err := json.NewEncoder(buf).Encode(v)
	if err != nil {
		if buf.Cap() <= maxPooledBufferBytes {
			jsonBufPool.Put(buf)
		}
		return nil, err
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	if buf.Cap() <= maxPooledBufferBytes {
		jsonBufPool.Put(buf)
	}
	return out, nil
}

func computeWeakETag(body []byte) string {
	h := fnv.New64a()
	_, _ = h.Write(body)
	return fmt.Sprintf(`W/"%x-%x"`, len(body), h.Sum64())
}

func etagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" || etag == "" {
		return false
	}
	target := strings.TrimPrefix(etag, "W/")
	for _, part := range strings.Split(ifNoneMatch, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" || cand == etag || strings.TrimPrefix(cand, "W/") == target {
			return true
		}
	}
	return false
}

func acceptsGzip(r *http.Request) bool {
	if r == nil {
		return false
	}
	ae := r.Header.Get("Accept-Encoding")
	if ae == "" {
		return false
	}
	for _, part := range strings.Split(ae, ",") {
		part = strings.TrimSpace(part)
		enc, params, hasParams := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		if !hasParams {
			return true
		}
		for _, param := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(param, "=")
			if !ok {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(k), "q") {
				continue
			}
			q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || math.IsNaN(q) || math.IsInf(q, 0) || q <= 0 {
				return false
			}
			return true
		}
		return true
	}
	return false
}

func writeEncodedJSON(w http.ResponseWriter, r *http.Request, status int, raw []byte, etag string, allowConditional bool) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Add("Vary", "Accept-Encoding")

	if allowConditional && etag != "" {
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("ETag", etag)
		if r != nil && etagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}

	if len(raw) >= minGzipBytes && acceptsGzip(r) {
		gzBuf := gzipBufPool.Get().(*bytes.Buffer)
		gzBuf.Reset()
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(gzBuf)
		_, wErr := gz.Write(raw)
		cErr := gz.Close()
		gzipWriterPool.Put(gz)
		if wErr == nil && cErr == nil && gzBuf.Len() < len(raw) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(gzBuf.Len()))
			w.WriteHeader(status)
			_, _ = w.Write(gzBuf.Bytes())
			if gzBuf.Cap() <= maxPooledBufferBytes {
				gzipBufPool.Put(gzBuf)
			}
			return
		}
		if gzBuf.Cap() <= maxPooledBufferBytes {
			gzipBufPool.Put(gzBuf)
		}
	}

	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeJSONForRequest(w http.ResponseWriter, r *http.Request, status int, v any, allowConditional bool) {
	raw, err := marshalJSONBytes(v)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "encode_error", "failed to encode json response")
		return
	}
	var etag string
	if allowConditional {
		etag = computeWeakETag(raw)
	}
	writeEncodedJSON(w, r, status, raw, etag, allowConditional)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	writeJSONForRequest(w, nil, status, v, false)
}

type jsonErrorPayload struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	raw, _ := json.Marshal(jsonErrorPayload{
		Error:   code,
		Message: message,
	})
	raw = append(raw, '\n')
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
