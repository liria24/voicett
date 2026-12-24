//go:build !cgo || nochibi

package main

import "errors"

func openNativeEngine(_, _, _ string) (chibiWorkerEngine, error) {
	return nil, errors.New("chibi-worker: built without CGO/libchibi_tts_c; rebuild with CGO_ENABLED=1")
}
