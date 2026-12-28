//go:build cgo && !nochibi

package main

/*
#cgo pkg-config: chibi_tts opus
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <chibi_tts.h>
#include <opus/opus.h>

static OpusEncoder *chibi_create_opus_encoder(int sample_rate, int bitrate, int complexity, int *out_err) {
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

static int chibi_reset_opus_encoder(OpusEncoder *enc) {
	return opus_encoder_ctl(enc, OPUS_RESET_STATE);
}

static void chibi_write_le32(unsigned char *dst, uint32_t v) {
	dst[0] = (unsigned char)(v & 0xffu);
	dst[1] = (unsigned char)((v >> 8) & 0xffu);
	dst[2] = (unsigned char)((v >> 16) & 0xffu);
	dst[3] = (unsigned char)((v >> 24) & 0xffu);
}

static int chibi_encode_f32_24k_mono_batch(
	OpusEncoder *enc,
	const float *samples,
	size_t n_samples,
	float gain,
	size_t max_frames,
	unsigned char *out_buf,
	size_t out_cap,
	size_t *out_written,
	size_t *out_frames
) {
	const size_t frame_samples = 480; // 20ms at 24kHz
	const size_t max_pkt = 4000;
	float frame[480];
	size_t offset = 0;
	size_t pos = 0;
	size_t frames = 0;

	if (!(gain > 0.0f) || gain != gain) {
		gain = 0.0f;
	}

	while (frames < max_frames && offset < n_samples) {
		if (pos + 4 + max_pkt > out_cap) {
			break;
		}
		size_t remain = n_samples - offset;
		size_t copy_n = remain < frame_samples ? remain : frame_samples;
		if (gain == 0.0f) {
			memset(frame, 0, sizeof(frame));
		} else {
			for (size_t i = 0; i < copy_n; i++) {
				float s = samples[offset + i] * gain;
				if (s != s) {
					s = 0.0f;
				} else if (s > 1.0f) {
					s = 1.0f;
				} else if (s < -1.0f) {
					s = -1.0f;
				}
				frame[i] = s;
			}
			if (copy_n < frame_samples) {
				memset(frame + copy_n, 0, (frame_samples - copy_n) * sizeof(float));
			}
		}

		opus_int32 n = opus_encode_float(enc, frame, (int)frame_samples, out_buf + pos + 4, (opus_int32)max_pkt);
		if (n < 0) {
			*out_written = pos;
			*out_frames = frames;
			return (int)n;
		}
		chibi_write_le32(out_buf + pos, (uint32_t)n);
		pos += 4 + (size_t)n;
		offset += frame_samples;
		frames++;
	}

	*out_written = pos;
	*out_frames = frames;
	return 0;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/liria24/voicett/internal/pagecache"
)

const (
	chibiSampleRate     = 24000
	chibiFrameSamples   = 480 // 20ms at 24kHz
	chibiOpusBitrate    = 24000
	chibiOpusComplexity = 3
	chibiBatchFrames    = 20 // 400ms per batch flush
	chibiBatchBufBytes  = 32 * 1024
	chibiEncodePoolCap  = 8
	defaultChibiVoiceID = "mio"
)

type chibiEncodeSlot struct {
	opusEnc  *C.OpusEncoder
	batchBuf []byte
}

func newChibiEncodeSlot() (*chibiEncodeSlot, error) {
	var opusErr C.int
	opusEnc := C.chibi_create_opus_encoder(chibiSampleRate, chibiOpusBitrate, chibiOpusComplexity, &opusErr)
	if opusEnc == nil {
		return nil, fmt.Errorf("failed to initialize Opus encoder (code=%d)", int(opusErr))
	}
	return &chibiEncodeSlot{
		opusEnc:  opusEnc,
		batchBuf: make([]byte, chibiBatchBufBytes),
	}, nil
}

func (s *chibiEncodeSlot) close() {
	if s == nil {
		return
	}
	if s.opusEnc != nil {
		C.opus_encoder_destroy(s.opusEnc)
		s.opusEnc = nil
	}
}

type nativeChibiWorkerEngine struct {
	mu         sync.RWMutex
	closed     bool
	ttsPath    string
	yomiPath   string
	wordsPath  string
	ptr        *C.ChibiEngine
	encPool    chan *chibiEncodeSlot
	sampleRate int
	voices     []string
}

func chibiErr(op string, rc C.int, cErr *C.char) error {
	msg := "unknown error"
	if cErr != nil {
		msg = C.GoString(cErr)
		C.chibi_string_free(cErr)
	}
	return fmt.Errorf("%s failed (rc=%d): %s", op, int(rc), msg)
}

func openNativeEngine(ttsPath, yomiPath, wordsPath string) (chibiWorkerEngine, error) {
	cTTS := C.CString(ttsPath)
	defer C.free(unsafe.Pointer(cTTS))
	cYomi := C.CString(yomiPath)
	defer C.free(unsafe.Pointer(cYomi))

	var cWords *C.char
	if wordsPath != "" {
		cWords = C.CString(wordsPath)
		defer C.free(unsafe.Pointer(cWords))
	}

	var eng *C.ChibiEngine
	var cErr *C.char
	rc := C.chibi_engine_open(cTTS, cYomi, cWords, &eng, &cErr)
	if rc != 0 || eng == nil {
		return nil, chibiErr("chibi_engine_open", rc, cErr)
	}

	sr := int(C.chibi_engine_sample_rate(eng))
	if sr != 0 && sr != chibiSampleRate {
		C.chibi_engine_close(eng)
		return nil, fmt.Errorf("unexpected chibi sample rate %d (expected %d)", sr, chibiSampleRate)
	}
	count := int(C.chibi_engine_voice_count(eng))
	voices := make([]string, 0, count)
	for i := range count {
		if namePtr := C.chibi_engine_voice_name(eng, C.size_t(i)); namePtr != nil {
			voices = append(voices, C.GoString(namePtr))
		}
	}

	// Pre-create a single Opus encoder slot so single-request latency matches baseline with zero extra RAM;
	// additional slots are created lazily on concurrent synthesis and bounded by chibiEncodePoolCap.
	firstSlot, err := newChibiEncodeSlot()
	if err != nil {
		C.chibi_engine_close(eng)
		return nil, err
	}
	pool := make(chan *chibiEncodeSlot, chibiEncodePoolCap)
	pool <- firstSlot

	return &nativeChibiWorkerEngine{
		ttsPath:    ttsPath,
		yomiPath:   yomiPath,
		wordsPath:  wordsPath,
		ptr:        eng,
		encPool:    pool,
		sampleRate: sr,
		voices:     voices,
	}, nil
}

func (e *nativeChibiWorkerEngine) acquireEncodeSlot() (*chibiEncodeSlot, error) {
	select {
	case slot := <-e.encPool:
		return slot, nil
	default:
		return newChibiEncodeSlot()
	}
}

func (e *nativeChibiWorkerEngine) releaseEncodeSlot(slot *chibiEncodeSlot) {
	if slot == nil {
		return
	}
	select {
	case e.encPool <- slot:
	default:
		slot.close()
	}
}

func (e *nativeChibiWorkerEngine) resolveVoiceIndex(want string) int {
	target := strings.ToLower(strings.TrimSpace(want))
	for i, v := range e.voices {
		if strings.ToLower(strings.TrimSpace(v)) == target {
			return i
		}
	}
	for i, v := range e.voices {
		if strings.ToLower(strings.TrimSpace(v)) == defaultChibiVoiceID {
			return i
		}
	}
	return 0
}

func (e *nativeChibiWorkerEngine) SynthesizeStream(
	voiceID string,
	text string,
	speed float64,
	pitchSemitones float64,
	gain float64,
	startResponse func(),
	writeChunk func([]byte) error,
) error {
	if text == "" {
		return errors.New("empty synthesis text")
	}

	// ChibiEngine is Send+Sync (immutable reads after open), so RLock allows parallel
	// multi-core synthesis while Close() waits cleanly for all in-flight calls to finish.
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.closed || e.ptr == nil {
		return errors.New("engine is closed")
	}

	voiceIdx := e.resolveVoiceIndex(voiceID)
	pitchShift := float32(pitchSemitones * math.Ln2 / 12.0)
	textBytes := []byte(text)

	var outSamples *C.float
	var outLen C.size_t
	var cErr *C.char
	rc := C.chibi_engine_synthesize(
		e.ptr,
		(*C.char)(unsafe.Pointer(&textBytes[0])),
		C.size_t(len(textBytes)),
		C.uint32_t(voiceIdx),
		C.float(speed),
		C.float(pitchShift),
		C.float(1.0),
		C.uint32_t(0),
		&outSamples,
		&outLen,
		&cErr,
	)
	runtime.KeepAlive(textBytes)

	if rc != 0 {
		return chibiErr("chibi_engine_synthesize", rc, cErr)
	}
	if outSamples == nil || outLen == 0 {
		if outSamples != nil {
			C.chibi_f32_free(outSamples, outLen)
		}
		return errors.New("chibi_engine_synthesize returned empty audio")
	}
	defer C.chibi_f32_free(outSamples, outLen)

	slot, err := e.acquireEncodeSlot()
	if err != nil {
		return err
	}
	defer e.releaseEncodeSlot(slot)

	if ctl := C.chibi_reset_opus_encoder(slot.opusEnc); ctl != C.OPUS_OK {
		return fmt.Errorf("opus reset failed (code=%d)", int(ctl))
	}

	if startResponse != nil {
		startResponse()
	}

	fGain := float32(0)
	if gain > 0 && !math.IsNaN(gain) && !math.IsInf(gain, 0) {
		fGain = float32(gain)
	}
	borrowed := unsafe.Slice((*float32)(unsafe.Pointer(outSamples)), int(outLen))
	total := len(borrowed)
	for offset := 0; offset < total; {
		var written C.size_t
		var frames C.size_t
		encRC := C.chibi_encode_f32_24k_mono_batch(
			slot.opusEnc,
			(*C.float)(unsafe.Pointer(&borrowed[offset])),
			C.size_t(total-offset),
			C.float(fGain),
			C.size_t(chibiBatchFrames),
			(*C.uchar)(unsafe.Pointer(&slot.batchBuf[0])),
			C.size_t(len(slot.batchBuf)),
			&written,
			&frames,
		)
		runtime.KeepAlive(slot.batchBuf)
		if encRC != 0 {
			return fmt.Errorf("opus_encode_float failed (code=%d)", int(encRC))
		}
		if frames == 0 {
			return errors.New("opus float32 batch encode produced zero frames")
		}
		if written > 0 {
			if err := writeChunk(slot.batchBuf[:int(written)]); err != nil {
				return err
			}
		}
		offset += int(frames) * chibiFrameSamples
	}
	return nil
}

func (e *nativeChibiWorkerEngine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	ttsPath, yomiPath, wordsPath := e.ttsPath, e.yomiPath, e.wordsPath
	for {
		select {
		case slot := <-e.encPool:
			slot.close()
		default:
			goto drained
		}
	}
drained:
	if e.ptr != nil {
		C.chibi_engine_close(e.ptr)
		e.ptr = nil
	}
	e.mu.Unlock()
	pagecache.EvictFiles([]string{ttsPath, yomiPath, wordsPath}, false)
	return nil
}
