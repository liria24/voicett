package server

import (
	"net/http"
	"slices"
	"strconv"
)

const hexDigits = "0123456789abcdef"

// appendJSONString appends s encoded as a strictly RFC 8259-compliant JSON string without reflection.
func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		if start < i {
			dst = append(dst, s[start:i]...)
		}
		switch c {
		case '"':
			dst = append(dst, `\"`...)
		case '\\':
			dst = append(dst, `\\`...)
		case '\b':
			dst = append(dst, `\b`...)
		case '\f':
			dst = append(dst, `\f`...)
		case '\n':
			dst = append(dst, `\n`...)
		case '\r':
			dst = append(dst, `\r`...)
		case '\t':
			dst = append(dst, `\t`...)
		default:
			dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0x0f])
		}
		start = i + 1
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}

// handleHealth never contacts voicevox-go so idle teardown remains unaffected.
// It returns an opaque process boot_id (plus optional boot_mode and draining flags) so external
// monitors can distinguish seamless deploy handoffs from disruptive restarts and active drains,
// encoding the compact JSON directly to avoid reflection and map allocations on frequent probes.
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	var modules map[string]bool
	if s.healthFn != nil {
		modules = s.healthFn()
	}
	buf := make([]byte, 0, 192)
	buf = append(buf, `{"boot_id":`...)
	buf = appendJSONString(buf, s.bootID)
	if s.cfg.HealthMetaProvider != nil {
		meta := s.cfg.HealthMetaProvider()
		if meta.BootMode != "" {
			buf = append(buf, `,"boot_mode":`...)
			buf = appendJSONString(buf, meta.BootMode)
		}
		buf = append(buf, `,"draining":`...)
		buf = strconv.AppendBool(buf, meta.Draining)
	}
	buf = append(buf, `,"modules":`...)
	if modules == nil {
		buf = append(buf, "null"...)
	} else {
		buf = append(buf, '{')
		if len(modules) > 0 {
			var keyBuf [8]string
			keys := keyBuf[:0]
			if len(modules) > len(keyBuf) {
				keys = make([]string, 0, len(modules))
			}
			for k := range modules {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for i, k := range keys {
				if i > 0 {
					buf = append(buf, ',')
				}
				buf = appendJSONString(buf, k)
				buf = append(buf, ':')
				buf = strconv.AppendBool(buf, modules[k])
			}
		}
		buf = append(buf, '}')
	}
	buf = append(buf, `,"status":"ok"}`...)
	buf = append(buf, '\n')

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(buf)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf)
}
