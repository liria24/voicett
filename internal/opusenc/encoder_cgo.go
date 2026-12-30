//go:build cgo && !noopus

package opusenc

/*
#cgo pkg-config: opus
#include <opus/opus.h>

static OpusEncoder *opusenc_create_mono_voip(int sample_rate, int bitrate, int complexity, int *out_err) {
	int err = OPUS_OK;
	OpusEncoder *enc = opus_encoder_create((opus_int32)sample_rate, 1, OPUS_APPLICATION_VOIP, &err);
	if (err != OPUS_OK || enc == NULL) {
		if (out_err != NULL) {
			*out_err = err;
		}
		return NULL;
	}
	err = opus_encoder_ctl(enc, OPUS_SET_BITRATE((opus_int32)bitrate));
	if (err == OPUS_OK) {
		err = opus_encoder_ctl(enc, OPUS_SET_COMPLEXITY((opus_int32)complexity));
	}
	if (err == OPUS_OK) {
		err = opus_encoder_ctl(enc, OPUS_SET_SIGNAL(OPUS_SIGNAL_VOICE));
	}
	if (err != OPUS_OK) {
		opus_encoder_destroy(enc);
		if (out_err != NULL) {
			*out_err = err;
		}
		return NULL;
	}
	if (out_err != NULL) {
		*out_err = OPUS_OK;
	}
	return enc;
}

static inline int opusenc_reset(OpusEncoder *enc) {
	return opus_encoder_ctl(enc, OPUS_RESET_STATE);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"
)

// Encoder owns a native libopus OpusEncoder handle configured for mono VOIP speech.
type Encoder struct {
	ptr *C.OpusEncoder
}

// NewMonoVOIP creates a mono VOIP libopus encoder configured with the requested
// sample rate, bitrate, complexity, and OPUS_SIGNAL_VOICE hint.
func NewMonoVOIP(sampleRate, bitrate, complexity int) (*Encoder, error) {
	var errCode C.int
	enc := C.opusenc_create_mono_voip(C.int(sampleRate), C.int(bitrate), C.int(complexity), &errCode)
	if enc == nil {
		return nil, fmt.Errorf("opusenc: create failed (sample_rate=%d, code=%d)", sampleRate, int(errCode))
	}
	return &Encoder{ptr: enc}, nil
}

// Reset resets internal encoder state so a pooled encoder behaves like a fresh instance.
func (e *Encoder) Reset() error {
	if e == nil || e.ptr == nil {
		return errors.New("opusenc: encoder closed")
	}
	if ctl := C.opusenc_reset(e.ptr); ctl != C.OPUS_OK {
		return fmt.Errorf("opusenc: reset failed (code=%d)", int(ctl))
	}
	return nil
}

// EncodeInt16 encodes a single frame of mono int16 PCM samples into dst, returning
// the encoded packet length in bytes.
func (e *Encoder) EncodeInt16(pcm []int16, dst []byte) (int, error) {
	if e == nil || e.ptr == nil {
		return 0, errors.New("opusenc: encoder closed")
	}
	if len(pcm) == 0 || len(dst) == 0 {
		return 0, errors.New("opusenc: empty pcm or dst buffer")
	}
	n := C.opus_encode(
		e.ptr,
		(*C.opus_int16)(unsafe.Pointer(&pcm[0])),
		C.int(len(pcm)),
		(*C.uchar)(unsafe.Pointer(&dst[0])),
		C.opus_int32(len(dst)),
	)
	runtime.KeepAlive(pcm)
	runtime.KeepAlive(dst)
	if n < 0 {
		return 0, fmt.Errorf("opusenc: encode failed (code=%d)", int(n))
	}
	return int(n), nil
}

// RawPtr returns the underlying *OpusEncoder C pointer for caller-owned batch CGO loops.
// Callers must keep the Encoder alive and never destroy the returned pointer directly.
func (e *Encoder) RawPtr() unsafe.Pointer {
	if e == nil {
		return nil
	}
	return unsafe.Pointer(e.ptr)
}

// Close releases the underlying native OpusEncoder. Calling Close more than once is safe.
func (e *Encoder) Close() {
	if e == nil || e.ptr == nil {
		return
	}
	C.opus_encoder_destroy(e.ptr)
	e.ptr = nil
}
