//go:build cgo && !noopus

package speech

/*
#cgo pkg-config: opus
#include <opus/opus.h>
#include <stddef.h>
#include <stdint.h>
#include <string.h>

static inline int set_opus_bitrate(OpusEncoder *enc, opus_int32 bitrate) {
	return opus_encoder_ctl(enc, OPUS_SET_BITRATE(bitrate));
}

static inline int set_opus_complexity(OpusEncoder *enc, opus_int32 complexity) {
	return opus_encoder_ctl(enc, OPUS_SET_COMPLEXITY(complexity));
}

static inline int set_opus_signal_voice(OpusEncoder *enc) {
	return opus_encoder_ctl(enc, OPUS_SET_SIGNAL(OPUS_SIGNAL_VOICE));
}

static inline int get_opus_complexity(OpusEncoder *enc, opus_int32 *out) {
	return opus_encoder_ctl(enc, OPUS_GET_COMPLEXITY(out));
}

static inline int get_opus_signal(OpusEncoder *enc, opus_int32 *out) {
	return opus_encoder_ctl(enc, OPUS_GET_SIGNAL(out));
}

static inline int reset_opus_encoder(OpusEncoder *enc) {
	return opus_encoder_ctl(enc, OPUS_RESET_STATE);
}

static inline int reset_opus_decoder(OpusDecoder *dec) {
	return opus_decoder_ctl(dec, OPUS_RESET_STATE);
}

static inline void write_le32(unsigned char *dst, uint32_t v) {
	dst[0] = (unsigned char)(v & 0xffu);
	dst[1] = (unsigned char)((v >> 8) & 0xffu);
	dst[2] = (unsigned char)((v >> 16) & 0xffu);
	dst[3] = (unsigned char)((v >> 24) & 0xffu);
}

static inline uint32_t read_le32(const unsigned char *src) {
	return (uint32_t)src[0] |
		((uint32_t)src[1] << 8) |
		((uint32_t)src[2] << 16) |
		((uint32_t)src[3] << 24);
}

static inline opus_int16 scale_sample_q15(opus_int16 sample, int64_t scale_q15) {
	int64_t prod = (int64_t)sample * scale_q15;
	if (prod >= 0) {
		prod = (prod + 16384) >> 15;
	} else {
		prod = -((-prod + 16384) >> 15);
	}
	if (prod > 32767) {
		return 32767;
	}
	if (prod < -32768) {
		return -32768;
	}
	return (opus_int16)prod;
}

static inline int rescale_opus_mono_batch(
	OpusDecoder *dec,
	OpusEncoder *enc,
	int frame_samples,
	int max_decode_samples,
	const unsigned char *in_buf,
	size_t in_len,
	int64_t scale_q15,
	unsigned char *out_buf,
	size_t out_cap,
	size_t *out_written
) {
	const size_t max_pkt = 4000;
	opus_int16 dec_pcm[5760];
	opus_int16 enc_frame[960];
	int acc = 0;
	size_t in_pos = 0;
	size_t out_pos = 0;

	if (frame_samples <= 0 || frame_samples > 960 || max_decode_samples <= 0 || max_decode_samples > 5760) {
		return -1004;
	}

	while (in_pos < in_len) {
		if (in_pos + 4 > in_len) {
			return -1001;
		}
		uint32_t pkt_len = read_le32(in_buf + in_pos);
		in_pos += 4;
		if (pkt_len == 0 || pkt_len > max_pkt || in_pos + pkt_len > in_len) {
			return -1002;
		}
		int n_dec = opus_decode(dec, in_buf + in_pos, (opus_int32)pkt_len, dec_pcm, max_decode_samples, 0);
		if (n_dec < 0) {
			return n_dec;
		}
		in_pos += pkt_len;

		for (int i = 0; i < n_dec; i++) {
			if (scale_q15 <= 0) {
				enc_frame[acc++] = 0;
			} else {
				enc_frame[acc++] = scale_sample_q15(dec_pcm[i], scale_q15);
			}
			if (acc == frame_samples) {
				if (out_pos + 4 + max_pkt > out_cap) {
					return -1003;
				}
				opus_int32 n_enc = opus_encode(enc, enc_frame, frame_samples, out_buf + out_pos + 4, (opus_int32)max_pkt);
				if (n_enc < 0) {
					return (int)n_enc;
				}
				write_le32(out_buf + out_pos, (uint32_t)n_enc);
				out_pos += 4 + (size_t)n_enc;
				acc = 0;
			}
		}
	}

	if (acc > 0) {
		memset(enc_frame + acc, 0, (size_t)(frame_samples - acc) * sizeof(opus_int16));
		if (out_pos + 4 + max_pkt > out_cap) {
			return -1003;
		}
		opus_int32 n_enc = opus_encode(enc, enc_frame, frame_samples, out_buf + out_pos + 4, (opus_int32)max_pkt);
		if (n_enc < 0) {
			return (int)n_enc;
		}
		write_le32(out_buf + out_pos, (uint32_t)n_enc);
		out_pos += 4 + (size_t)n_enc;
	}

	*out_written = out_pos;
	return 0;
}

static inline int rescale_opus_mono_packet(
	OpusDecoder *dec,
	OpusEncoder *enc,
	int frame_samples,
	int max_decode_samples,
	const unsigned char *in_pkt,
	size_t in_len,
	int64_t scale_q15,
	opus_int16 *acc_buf,
	int *acc_len,
	unsigned char *out_buf,
	size_t out_cap,
	size_t *out_written
) {
	const size_t max_pkt = 4000;
	opus_int16 dec_pcm[5760];
	size_t out_pos = 0;

	if (dec == NULL || enc == NULL || frame_samples <= 0 || frame_samples > 960 || max_decode_samples <= 0 || max_decode_samples > 5760) {
		return -1004;
	}
	if (in_pkt == NULL || in_len == 0 || in_len > max_pkt || acc_buf == NULL || acc_len == NULL || out_buf == NULL || out_written == NULL) {
		return -1002;
	}
	int acc = *acc_len;
	if (acc < 0 || acc >= frame_samples) {
		return -1004;
	}

	int n_dec = opus_decode(dec, in_pkt, (opus_int32)in_len, dec_pcm, max_decode_samples, 0);
	if (n_dec < 0) {
		return n_dec;
	}

	for (int i = 0; i < n_dec; i++) {
		if (scale_q15 <= 0) {
			acc_buf[acc++] = 0;
		} else {
			acc_buf[acc++] = scale_sample_q15(dec_pcm[i], scale_q15);
		}
		if (acc == frame_samples) {
			if (out_pos + 4 + max_pkt > out_cap) {
				*acc_len = 0;
				return -1003;
			}
			opus_int32 n_enc = opus_encode(enc, acc_buf, frame_samples, out_buf + out_pos + 4, (opus_int32)max_pkt);
			if (n_enc < 0) {
				*acc_len = 0;
				return (int)n_enc;
			}
			write_le32(out_buf + out_pos, (uint32_t)n_enc);
			out_pos += 4 + (size_t)n_enc;
			acc = 0;
		}
	}

	*acc_len = acc;
	*out_written = out_pos;
	return 0;
}

static inline int rescale_opus_mono_chunk(
	OpusDecoder *dec,
	OpusEncoder *enc,
	int frame_samples,
	int max_decode_samples,
	const unsigned char *in_buf,
	size_t in_len,
	int64_t scale_q15,
	opus_int16 *acc_buf,
	int *acc_len,
	unsigned char *out_buf,
	size_t out_cap,
	size_t *in_consumed,
	size_t *out_written,
	size_t *out_frames
) {
	const size_t max_pkt = 4000;
	// A single 120ms Opus packet plus residual acc (< frame_samples) can emit at most 6 20ms frames.
	const size_t max_single_pkt_out = 6 * (4 + max_pkt);
	opus_int16 dec_pcm[5760];
	size_t in_pos = 0;
	size_t out_pos = 0;
	size_t frames = 0;

	if (dec == NULL || enc == NULL || frame_samples <= 0 || frame_samples > 960 || max_decode_samples <= 0 || max_decode_samples > 5760) {
		return -1004;
	}
	if (in_buf == NULL || acc_buf == NULL || acc_len == NULL || out_buf == NULL || in_consumed == NULL || out_written == NULL || out_frames == NULL) {
		return -1002;
	}
	int acc = *acc_len;
	if (acc < 0 || acc >= frame_samples) {
		return -1004;
	}
	if (out_cap < max_single_pkt_out) {
		return -1003;
	}

	while (in_pos < in_len) {
		if (out_pos > 0 && out_pos + max_single_pkt_out > out_cap) {
			break;
		}
		if (in_pos + 4 > in_len) {
			*acc_len = acc;
			*in_consumed = in_pos;
			*out_written = out_pos;
			*out_frames = frames;
			return -1001;
		}
		uint32_t pkt_len = read_le32(in_buf + in_pos);
		if (pkt_len == 0 || pkt_len > max_pkt || in_pos + 4 + pkt_len > in_len) {
			*acc_len = acc;
			*in_consumed = in_pos;
			*out_written = out_pos;
			*out_frames = frames;
			return -1002;
		}
		int n_dec = opus_decode(dec, in_buf + in_pos + 4, (opus_int32)pkt_len, dec_pcm, max_decode_samples, 0);
		if (n_dec < 0) {
			*acc_len = acc;
			*in_consumed = in_pos;
			*out_written = out_pos;
			*out_frames = frames;
			return n_dec;
		}
		in_pos += 4 + pkt_len;

		for (int i = 0; i < n_dec; i++) {
			if (scale_q15 <= 0) {
				acc_buf[acc++] = 0;
			} else {
				acc_buf[acc++] = scale_sample_q15(dec_pcm[i], scale_q15);
			}
			if (acc == frame_samples) {
				if (out_pos + 4 + max_pkt > out_cap) {
					*acc_len = 0;
					*in_consumed = in_pos;
					*out_written = out_pos;
					*out_frames = frames;
					return -1003;
				}
				opus_int32 n_enc = opus_encode(enc, acc_buf, frame_samples, out_buf + out_pos + 4, (opus_int32)max_pkt);
				if (n_enc < 0) {
					*acc_len = 0;
					*in_consumed = in_pos;
					*out_written = out_pos;
					*out_frames = frames;
					return (int)n_enc;
				}
				write_le32(out_buf + out_pos, (uint32_t)n_enc);
				out_pos += 4 + (size_t)n_enc;
				frames++;
				acc = 0;
			}
		}
	}

	*acc_len = acc;
	*in_consumed = in_pos;
	*out_written = out_pos;
	*out_frames = frames;
	return 0;
}

static inline int flush_opus_mono_acc(
	OpusEncoder *enc,
	int frame_samples,
	opus_int16 *acc_buf,
	int *acc_len,
	unsigned char *out_buf,
	size_t out_cap,
	size_t *out_written
) {
	const size_t max_pkt = 4000;
	if (enc == NULL || frame_samples <= 0 || frame_samples > 960 || acc_buf == NULL || acc_len == NULL || out_buf == NULL || out_written == NULL) {
		return -1004;
	}
	int acc = *acc_len;
	if (acc < 0) {
		return -1004;
	}
	if (acc == 0) {
		*out_written = 0;
		return 0;
	}
	if (acc >= frame_samples || out_cap < max_pkt) {
		return -1003;
	}
	memset(acc_buf + acc, 0, (size_t)(frame_samples - acc) * sizeof(opus_int16));
	opus_int32 n_enc = opus_encode(enc, acc_buf, frame_samples, out_buf, (opus_int32)max_pkt);
	*acc_len = 0;
	if (n_enc < 0) {
		return (int)n_enc;
	}
	*out_written = (size_t)n_enc;
	return 0;
}

static inline int encode_f32_24k_mono_batch(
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
	const size_t frame_samples = 480;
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
		write_le32(out_buf + pos, (uint32_t)n);
		pos += 4 + (size_t)n;
		offset += frame_samples;
		frames++;
	}

	*out_written = pos;
	*out_frames = frames;
	return 0;
}

static inline int encode_pcm_48k_batch(
	OpusEncoder *enc,
	const unsigned char *pcm,
	size_t pcm_bytes,
	int channels,
	size_t max_frames,
	unsigned char *out_buf,
	size_t out_cap,
	size_t *out_written,
	size_t *out_frames
) {
	const int frame_samples = 960;
	const size_t max_pkt = 4000;
	size_t frame_bytes = (size_t)frame_samples * (size_t)channels * 2;
	opus_int16 frame[960 * 2];
	size_t offset = 0;
	size_t pos = 0;
	size_t frames = 0;

	while (frames < max_frames && offset < pcm_bytes) {
		if (pos + 4 + max_pkt > out_cap) {
			break;
		}
		size_t remain = pcm_bytes - offset;
		if (remain >= frame_bytes) {
			memcpy(frame, pcm + offset, frame_bytes);
		} else {
			memset(frame, 0, frame_bytes);
			memcpy(frame, pcm + offset, remain);
		}

		opus_int32 n = opus_encode(enc, frame, frame_samples, out_buf + pos + 4, (opus_int32)max_pkt);
		if (n < 0) {
			*out_written = pos;
			*out_frames = frames;
			return (int)n;
		}
		write_le32(out_buf + pos, (uint32_t)n);
		pos += 4 + (size_t)n;
		offset += frame_bytes;
		frames++;
	}

	*out_written = pos;
	*out_frames = frames;
	return 0;
}
*/
import "C"

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"unsafe"
)

const (
	opusFrameSamplesPerChannel = 960  // 20ms at 48kHz
	opusFrameSamples24k        = 480  // 20ms at 24kHz
	opusMaxDecodeSamples48k    = 5760 // 120ms max Opus packet at 48kHz
	opusMaxDecodeSamples24k    = 2880 // 120ms max Opus packet at 24kHz
	chibiOpusSampleRate        = 24000
	opusStereoChannels         = 2
	opusMonoChannels           = 1
	maxOpusPacketBytes         = 4000
	defaultOpusBitrate         = 24000
	defaultOpusBitrate24kMono  = 24000
	defaultOpusComplexity      = 3
	opusSignalVoice            = int(C.OPUS_SIGNAL_VOICE)
	opusMaxBatchFrames         = 100 // 2s max per CGO call
	opusEncoderPoolCap         = 16
)

func opusEncoderComplexity(enc *C.OpusEncoder) (int, error) {
	var val C.opus_int32
	if ctl := C.get_opus_complexity(enc, &val); ctl != C.OPUS_OK {
		return 0, fmt.Errorf("opus get complexity failed: code %d", int(ctl))
	}
	return int(val), nil
}

func opusEncoderSignal(enc *C.OpusEncoder) (int, error) {
	var val C.opus_int32
	if ctl := C.get_opus_signal(enc, &val); ctl != C.OPUS_OK {
		return 0, fmt.Errorf("opus get signal failed: code %d", int(ctl))
	}
	return int(val), nil
}

// OpusEncoder encodes PCM audio into 4-byte little-endian length-prefixed
// raw Opus frames compatible with disgo voice.NewOpusReader.
type OpusEncoder interface {
	EncodePCM48kStereo(pcm []byte) ([]byte, error)
	EncodePCM48kMono(pcm []byte) ([]byte, error)
	EncodeFloat32_24kMono(samples []float32, gain float64) ([]byte, error)
}

type cgoOpusEncoder struct {
	mu          sync.RWMutex
	closed      bool
	monoPool    chan *C.OpusEncoder
	stereoPool  chan *C.OpusEncoder
	mono24kPool chan *C.OpusEncoder
	dec24kPool  chan *C.OpusDecoder
	dec48kPool  chan *C.OpusDecoder
}

// NewOpusEncoder creates an in-process pooled libopus encoder/rescaler via CGO.
func NewOpusEncoder() OpusEncoder {
	return &cgoOpusEncoder{
		monoPool:    make(chan *C.OpusEncoder, opusEncoderPoolCap),
		stereoPool:  make(chan *C.OpusEncoder, opusEncoderPoolCap),
		mono24kPool: make(chan *C.OpusEncoder, opusEncoderPoolCap),
		dec24kPool:  make(chan *C.OpusDecoder, opusEncoderPoolCap),
		dec48kPool:  make(chan *C.OpusDecoder, opusEncoderPoolCap),
	}
}

func (e *cgoOpusEncoder) poolFor(sampleRate, channels int) chan *C.OpusEncoder {
	if sampleRate == chibiOpusSampleRate && channels == opusMonoChannels {
		return e.mono24kPool
	}
	if channels == opusMonoChannels {
		return e.monoPool
	}
	return e.stereoPool
}

func (e *cgoOpusEncoder) decoderPoolFor(sampleRate int) chan *C.OpusDecoder {
	if sampleRate == chibiOpusSampleRate {
		return e.dec24kPool
	}
	return e.dec48kPool
}

func (e *cgoOpusEncoder) acquire(sampleRate, channels int, application C.int, bitrate int) (*C.OpusEncoder, error) {
	pool := e.poolFor(sampleRate, channels)
	e.mu.RLock()
	closed := e.closed
	var enc *C.OpusEncoder
	if !closed {
		select {
		case enc = <-pool:
		default:
		}
	}
	e.mu.RUnlock()

	if enc != nil {
		if ctl := C.reset_opus_encoder(enc); ctl == C.OPUS_OK {
			return enc, nil
		}
		C.opus_encoder_destroy(enc)
	}

	var errCode C.int
	enc = C.opus_encoder_create(C.opus_int32(sampleRate), C.int(channels), application, &errCode)
	if errCode != C.OPUS_OK || enc == nil {
		return nil, fmt.Errorf("opus_encoder_create failed: code %d", int(errCode))
	}
	if ctl := C.set_opus_bitrate(enc, C.opus_int32(bitrate)); ctl != C.OPUS_OK {
		C.opus_encoder_destroy(enc)
		return nil, fmt.Errorf("opus set bitrate failed: code %d", int(ctl))
	}
	if ctl := C.set_opus_complexity(enc, C.opus_int32(defaultOpusComplexity)); ctl != C.OPUS_OK {
		C.opus_encoder_destroy(enc)
		return nil, fmt.Errorf("opus set complexity failed: code %d", int(ctl))
	}
	if ctl := C.set_opus_signal_voice(enc); ctl != C.OPUS_OK {
		C.opus_encoder_destroy(enc)
		return nil, fmt.Errorf("opus set signal voice failed: code %d", int(ctl))
	}
	return enc, nil
}

func (e *cgoOpusEncoder) release(sampleRate, channels int, enc *C.OpusEncoder) {
	if enc == nil {
		return
	}
	pool := e.poolFor(sampleRate, channels)
	e.mu.RLock()
	if !e.closed {
		select {
		case pool <- enc:
			e.mu.RUnlock()
			return
		default:
		}
	}
	e.mu.RUnlock()
	C.opus_encoder_destroy(enc)
}

func (e *cgoOpusEncoder) acquireDecoder(sampleRate int) (*C.OpusDecoder, error) {
	pool := e.decoderPoolFor(sampleRate)
	e.mu.RLock()
	closed := e.closed
	var dec *C.OpusDecoder
	if !closed {
		select {
		case dec = <-pool:
		default:
		}
	}
	e.mu.RUnlock()

	if dec != nil {
		if ctl := C.reset_opus_decoder(dec); ctl == C.OPUS_OK {
			return dec, nil
		}
		C.opus_decoder_destroy(dec)
	}

	var errCode C.int
	dec = C.opus_decoder_create(C.opus_int32(sampleRate), C.int(opusMonoChannels), &errCode)
	if errCode != C.OPUS_OK || dec == nil {
		return nil, fmt.Errorf("opus_decoder_create(%d) failed: code %d", sampleRate, int(errCode))
	}
	return dec, nil
}

func (e *cgoOpusEncoder) releaseDecoder(sampleRate int, dec *C.OpusDecoder) {
	if dec == nil {
		return
	}
	pool := e.decoderPoolFor(sampleRate)
	e.mu.RLock()
	if !e.closed {
		select {
		case pool <- dec:
			e.mu.RUnlock()
			return
		default:
		}
	}
	e.mu.RUnlock()
	C.opus_decoder_destroy(dec)
}

// DrainIdle destroys all currently idle pooled libopus encoder and decoder C objects
// without closing the pool so future voice sessions allocate fresh instances on demand.
func (e *cgoOpusEncoder) DrainIdle() {
	if e == nil {
		return
	}
	for _, pool := range []chan *C.OpusEncoder{e.monoPool, e.stereoPool, e.mono24kPool} {
		for {
			select {
			case enc := <-pool:
				C.opus_encoder_destroy(enc)
			default:
				goto nextEncPool
			}
		}
	nextEncPool:
	}
	for _, pool := range []chan *C.OpusDecoder{e.dec24kPool, e.dec48kPool} {
		for {
			select {
			case dec := <-pool:
				C.opus_decoder_destroy(dec)
			default:
				goto nextDecPool
			}
		}
	nextDecPool:
	}
}

// Close destroys all pooled libopus encoder and decoder instances.
func (e *cgoOpusEncoder) Close() error {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	e.DrainIdle()
	return nil
}

func (e *cgoOpusEncoder) EncodePCM48kStereo(pcm []byte) ([]byte, error) {
	return e.encodePCM48k(pcm, opusStereoChannels, C.OPUS_APPLICATION_VOIP)
}

func (e *cgoOpusEncoder) EncodePCM48kMono(pcm []byte) ([]byte, error) {
	return e.encodePCM48k(pcm, opusMonoChannels, C.OPUS_APPLICATION_VOIP)
}

// RescaleOpus24kMono decodes 4-byte LE length-prefixed 24 kHz mono Opus frames,
// applies linear gainRatio using Q15 fixed-point scaling, and re-encodes at 24 kbps VOIP.
func (e *cgoOpusEncoder) RescaleOpus24kMono(blob []byte, gainRatio float64) ([]byte, error) {
	return e.rescaleOpusMono(
		blob,
		gainRatio,
		chibiOpusSampleRate,
		opusFrameSamples24k,
		opusMaxDecodeSamples24k,
		defaultOpusBitrate24kMono,
		"opus rescale",
	)
}

// RescaleOpus48kMono decodes 4-byte LE length-prefixed 48 kHz mono Opus frames,
// applies linear gainRatio using Q15 fixed-point scaling, and re-encodes at 24 kbps VOIP.
func (e *cgoOpusEncoder) RescaleOpus48kMono(blob []byte, gainRatio float64) ([]byte, error) {
	return e.rescaleOpusMono(
		blob,
		gainRatio,
		ExpectedSampleRate,
		opusFrameSamplesPerChannel,
		opusMaxDecodeSamples48k,
		defaultOpusBitrate,
		"opus 48k rescale",
	)
}

func (e *cgoOpusEncoder) rescaleOpusMono(
	blob []byte,
	gainRatio float64,
	sampleRate int,
	frameSamples int,
	maxDecodeSamples int,
	bitrate int,
	label string,
) ([]byte, error) {
	if len(blob) == 0 {
		return nil, fmt.Errorf("%s: empty stream", label)
	}
	if math.IsNaN(gainRatio) || math.IsInf(gainRatio, 0) || gainRatio < 0 {
		return nil, fmt.Errorf("opus: invalid gain ratio %v", gainRatio)
	}
	if math.Abs(gainRatio-1.0) < 1e-6 {
		return blob, nil
	}

	dec, err := e.acquireDecoder(sampleRate)
	if err != nil {
		return nil, err
	}
	defer e.releaseDecoder(sampleRate, dec)

	enc, err := e.acquire(sampleRate, opusMonoChannels, C.OPUS_APPLICATION_VOIP, bitrate)
	if err != nil {
		return nil, err
	}
	defer e.release(sampleRate, opusMonoChannels, enc)

	scaleQ15 := gainToScaleQ15(gainRatio)
	frames := max(CountLE32OpusFrames(blob), 1)
	// Right-sized initial output buffer for 24kbps VOIP (~60B/frame) with headroom.
	outCap := max(len(blob)+len(blob)/2+maxOpusPacketBytes+64, frames*96+maxOpusPacketBytes+64)
	for attempt := 0; attempt < 2; attempt++ {
		out := make([]byte, outCap)
		var written C.size_t
		rc := C.rescale_opus_mono_batch(
			dec,
			enc,
			C.int(frameSamples),
			C.int(maxDecodeSamples),
			(*C.uchar)(unsafe.Pointer(&blob[0])),
			C.size_t(len(blob)),
			C.int64_t(scaleQ15),
			(*C.uchar)(unsafe.Pointer(&out[0])),
			C.size_t(len(out)),
			&written,
		)
		runtime.KeepAlive(blob)
		runtime.KeepAlive(out)
		if rc == -1003 && attempt == 0 {
			// Grow buffer once if decoded packets expanded (e.g. >20ms packets).
			_ = C.reset_opus_decoder(dec)
			_ = C.reset_opus_encoder(enc)
			outCap = frames*(maxOpusPacketBytes+4) + maxOpusPacketBytes + 64
			continue
		}
		if rc != 0 {
			return nil, fmt.Errorf("%s failed: code %d", label, int(rc))
		}
		if written == 0 {
			return nil, fmt.Errorf("%s produced empty stream", label)
		}
		return trimOpusOutput(out[:int(written)]), nil
	}
	return nil, fmt.Errorf("%s buffer exceeded", label)
}

func growOpusEncodeBuf(out []byte, remainingFrames int) []byte {
	const minFree = maxOpusPacketBytes + 4
	if cap(out)-len(out) >= minFree {
		return out
	}
	grown := make([]byte, len(out), len(out)+max(remainingFrames*80+minFree, minFree))
	copy(grown, out)
	return grown
}

// trimOpusOutput releases excess backing-array capacity when significantly over-allocated
// so queued/cached Opus blobs do not pin multi-x headroom under GOMEMLIMIT=64MiB.
func trimOpusOutput(out []byte) []byte {
	if cap(out) > len(out)*3/2 && cap(out)-len(out) > 4096 {
		trimmed := make([]byte, len(out))
		copy(trimmed, out)
		return trimmed
	}
	return out
}

var (
	_ OpusRescaler             = (*cgoOpusEncoder)(nil)
	_ OpusRescaler48k          = (*cgoOpusEncoder)(nil)
	_ StreamingOpusRescaler    = (*cgoOpusEncoder)(nil)
	_ StreamingOpusRescaler48k = (*cgoOpusEncoder)(nil)
	_ IdleDrainable            = (*cgoOpusEncoder)(nil)
)

const maxStreamingRescalePacketOutCap = 6 * (4 + maxOpusPacketBytes)

var (
	errOpusFrameRescalerClosed = errors.New("opus: frame rescaler closed")
	streamingRescaleOutBufPool = sync.Pool{
		New: func() any {
			return new([maxStreamingRescalePacketOutCap]byte)
		},
	}
)

type passthroughFrameRescaler struct{}

func (passthroughFrameRescaler) RescaleFrame(pkt []byte) ([][]byte, error) {
	if len(pkt) == 0 || len(pkt) > maxOpusPacketBytes {
		return nil, fmt.Errorf("opus: invalid packet length %d", len(pkt))
	}
	cp := make([]byte, len(pkt))
	copy(cp, pkt)
	return [][]byte{cp}, nil
}

func (passthroughFrameRescaler) Flush() ([]byte, error) { return nil, nil }
func (passthroughFrameRescaler) Close()                 {}

type cgoOpusFrameRescaler struct {
	mu               sync.Mutex
	closed           bool
	owner            *cgoOpusEncoder
	sampleRate       int
	frameSamples     int
	maxDecodeSamples int
	scaleQ15         int64
	label            string
	dec              *C.OpusDecoder
	enc              *C.OpusEncoder
	accBuf           [opusFrameSamplesPerChannel]C.opus_int16
	accLen           C.int
}

// NewFrameRescaler24kMono creates a stateful 24 kHz mono frame-by-frame Opus rescaler.
func (e *cgoOpusEncoder) NewFrameRescaler24kMono(gainRatio float64) (OpusFrameRescaler, error) {
	return e.newFrameRescalerMono(
		chibiOpusSampleRate,
		opusFrameSamples24k,
		opusMaxDecodeSamples24k,
		defaultOpusBitrate24kMono,
		gainRatio,
		"opus stream rescale",
	)
}

// NewFrameRescaler48kMono creates a stateful 48 kHz mono frame-by-frame Opus rescaler.
func (e *cgoOpusEncoder) NewFrameRescaler48kMono(gainRatio float64) (OpusFrameRescaler, error) {
	return e.newFrameRescalerMono(
		ExpectedSampleRate,
		opusFrameSamplesPerChannel,
		opusMaxDecodeSamples48k,
		defaultOpusBitrate,
		gainRatio,
		"opus 48k stream rescale",
	)
}

func (e *cgoOpusEncoder) newFrameRescalerMono(
	sampleRate int,
	frameSamples int,
	maxDecodeSamples int,
	bitrate int,
	gainRatio float64,
	label string,
) (OpusFrameRescaler, error) {
	if math.IsNaN(gainRatio) || math.IsInf(gainRatio, 0) || gainRatio < 0 {
		return nil, fmt.Errorf("opus: invalid gain ratio %v", gainRatio)
	}
	if math.Abs(gainRatio-1.0) < 1e-6 {
		return passthroughFrameRescaler{}, nil
	}

	dec, err := e.acquireDecoder(sampleRate)
	if err != nil {
		return nil, err
	}
	enc, err := e.acquire(sampleRate, opusMonoChannels, C.OPUS_APPLICATION_VOIP, bitrate)
	if err != nil {
		e.releaseDecoder(sampleRate, dec)
		return nil, err
	}

	return &cgoOpusFrameRescaler{
		owner:            e,
		sampleRate:       sampleRate,
		frameSamples:     frameSamples,
		maxDecodeSamples: maxDecodeSamples,
		scaleQ15:         gainToScaleQ15(gainRatio),
		label:            label,
		dec:              dec,
		enc:              enc,
	}, nil
}

func (r *cgoOpusFrameRescaler) RescaleFrame(pkt []byte) ([][]byte, error) {
	if len(pkt) == 0 || len(pkt) > maxOpusPacketBytes {
		return nil, fmt.Errorf("%s: invalid packet length %d", r.label, len(pkt))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.dec == nil || r.enc == nil {
		return nil, errOpusFrameRescalerClosed
	}

	scratch := streamingRescaleOutBufPool.Get().(*[maxStreamingRescalePacketOutCap]byte)
	defer streamingRescaleOutBufPool.Put(scratch)

	var written C.size_t
	rc := C.rescale_opus_mono_packet(
		r.dec,
		r.enc,
		C.int(r.frameSamples),
		C.int(r.maxDecodeSamples),
		(*C.uchar)(unsafe.Pointer(&pkt[0])),
		C.size_t(len(pkt)),
		C.int64_t(r.scaleQ15),
		&r.accBuf[0],
		&r.accLen,
		(*C.uchar)(unsafe.Pointer(&scratch[0])),
		C.size_t(len(scratch)),
		&written,
	)
	runtime.KeepAlive(pkt)
	runtime.KeepAlive(r)
	runtime.KeepAlive(scratch)
	if rc != 0 {
		return nil, fmt.Errorf("%s failed: code %d", r.label, int(rc))
	}
	if written == 0 {
		return nil, nil
	}

	raw := scratch[:int(written)]
	var frames [][]byte
	for pos := 0; pos < len(raw); {
		if pos+4 > len(raw) {
			return nil, fmt.Errorf("%s: truncated encoded frame header", r.label)
		}
		pktLen := int(binary.LittleEndian.Uint32(raw[pos : pos+4]))
		pos += 4
		if pktLen <= 0 || pktLen > maxOpusPacketBytes || pos+pktLen > len(raw) {
			return nil, fmt.Errorf("%s: invalid encoded frame length %d", r.label, pktLen)
		}
		cp := make([]byte, pktLen)
		copy(cp, raw[pos:pos+pktLen])
		frames = append(frames, cp)
		pos += pktLen
	}
	return frames, nil
}

const (
	streamingRescaleChunkScratchInitCap = 36 * 1024 // >= 24,024B worst-case single packet, fits ~200 VOIP frames in 1 CGO call
	streamingRescaleChunkScratchMaxCap  = 64 * 1024
)

var streamingRescaleChunkScratchPool = sync.Pool{
	New: func() any {
		buf := make([]byte, streamingRescaleChunkScratchInitCap)
		return &buf
	},
}

// RescaleLE32Chunk decodes, gain-scales, and re-encodes an entire LE32 Opus slice in one
// (or minimal) CGO transitions using a pooled scratch buffer, returning dstLE32 appended
// with the encoded LE32 frames and the total output frame count.
func (r *cgoOpusFrameRescaler) RescaleLE32Chunk(inLE32 []byte, dstLE32 []byte) ([]byte, int, error) {
	if len(inLE32) == 0 {
		return dstLE32, 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.dec == nil || r.enc == nil {
		return dstLE32, 0, errOpusFrameRescalerClosed
	}

	bufPtr := streamingRescaleChunkScratchPool.Get().(*[]byte)
	scratch := *bufPtr
	if len(scratch) < streamingRescaleChunkScratchInitCap {
		scratch = make([]byte, streamingRescaleChunkScratchInitCap)
	}
	defer func() {
		if cap(scratch) <= streamingRescaleChunkScratchMaxCap {
			*bufPtr = scratch[:cap(scratch)]
			streamingRescaleChunkScratchPool.Put(bufPtr)
		}
	}()

	totalFrames := 0
	for inPos := 0; inPos < len(inLE32); {
		var consumed, written, frames C.size_t
		rc := C.rescale_opus_mono_chunk(
			r.dec,
			r.enc,
			C.int(r.frameSamples),
			C.int(r.maxDecodeSamples),
			(*C.uchar)(unsafe.Pointer(&inLE32[inPos])),
			C.size_t(len(inLE32)-inPos),
			C.int64_t(r.scaleQ15),
			&r.accBuf[0],
			&r.accLen,
			(*C.uchar)(unsafe.Pointer(&scratch[0])),
			C.size_t(len(scratch)),
			&consumed,
			&written,
			&frames,
		)
		runtime.KeepAlive(inLE32)
		runtime.KeepAlive(r)
		runtime.KeepAlive(scratch)

		if written > 0 {
			w := int(written)
			if len(dstLE32) == 0 && rc == 0 && inPos+int(consumed) == len(inLE32) {
				// Exact-sized single allocation for whole-slice / cached-blob conversion.
				dstLE32 = make([]byte, w)
				copy(dstLE32, scratch[:w])
			} else {
				dstLE32 = append(dstLE32, scratch[:w]...)
			}
			totalFrames += int(frames)
		}
		if rc != 0 {
			return dstLE32, totalFrames, fmt.Errorf("%s chunk failed: code %d", r.label, int(rc))
		}
		if consumed == 0 {
			return dstLE32, totalFrames, fmt.Errorf("%s chunk made zero progress", r.label)
		}
		inPos += int(consumed)
	}
	return dstLE32, totalFrames, nil
}

func (r *cgoOpusFrameRescaler) Flush() ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.enc == nil || r.accLen <= 0 {
		return nil, nil
	}

	scratch := streamingRescaleOutBufPool.Get().(*[maxStreamingRescalePacketOutCap]byte)
	defer streamingRescaleOutBufPool.Put(scratch)

	var written C.size_t
	rc := C.flush_opus_mono_acc(
		r.enc,
		C.int(r.frameSamples),
		&r.accBuf[0],
		&r.accLen,
		(*C.uchar)(unsafe.Pointer(&scratch[0])),
		C.size_t(len(scratch)),
		&written,
	)
	runtime.KeepAlive(r)
	runtime.KeepAlive(scratch)
	if rc != 0 {
		return nil, fmt.Errorf("%s flush failed: code %d", r.label, int(rc))
	}
	if written == 0 {
		return nil, nil
	}
	cp := make([]byte, int(written))
	copy(cp, scratch[:int(written)])
	return cp, nil
}

func (r *cgoOpusFrameRescaler) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	dec := r.dec
	enc := r.enc
	owner := r.owner
	sr := r.sampleRate
	r.dec = nil
	r.enc = nil
	r.mu.Unlock()

	if owner != nil {
		owner.releaseDecoder(sr, dec)
		owner.release(sr, opusMonoChannels, enc)
	}
}

// encodePCMMonoPacketWithFrameSamples encodes mono int16 PCM packets of explicit duration
// (e.g. 10ms / 20ms / 40ms / 60ms) into LE32 length-prefixed Opus for multi-duration parity tests.
func (e *cgoOpusEncoder) encodePCMMonoPacketWithFrameSamples(sampleRate int, frameSamples int, pcm []int16) ([]byte, error) {
	if len(pcm) == 0 || frameSamples <= 0 || len(pcm)%frameSamples != 0 {
		return nil, fmt.Errorf("opus: invalid pcm len=%d for frameSamples=%d", len(pcm), frameSamples)
	}
	enc, err := e.acquire(sampleRate, opusMonoChannels, C.OPUS_APPLICATION_VOIP, defaultOpusBitrate)
	if err != nil {
		return nil, err
	}
	defer e.release(sampleRate, opusMonoChannels, enc)

	var out []byte
	var pktBuf [maxOpusPacketBytes]byte
	var lenBuf [4]byte
	for off := 0; off < len(pcm); off += frameSamples {
		n := C.opus_encode(
			enc,
			(*C.opus_int16)(unsafe.Pointer(&pcm[off])),
			C.int(frameSamples),
			(*C.uchar)(unsafe.Pointer(&pktBuf[0])),
			C.opus_int32(len(pktBuf)),
		)
		runtime.KeepAlive(pcm)
		if n < 0 {
			return nil, fmt.Errorf("opus_encode failed: code %d", int(n))
		}
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(n))
		out = append(out, lenBuf[:]...)
		out = append(out, pktBuf[:int(n)]...)
	}
	return out, nil
}

func (e *cgoOpusEncoder) encodePCM48k(pcm []byte, channels int, application C.int) ([]byte, error) {
	if len(pcm) == 0 {
		return nil, errors.New("opus: empty PCM buffer")
	}

	enc, err := e.acquire(ExpectedSampleRate, channels, application, defaultOpusBitrate)
	if err != nil {
		return nil, err
	}
	defer e.release(ExpectedSampleRate, channels, enc)

	frameBytes := opusFrameSamplesPerChannel * channels * 2
	numFrames := (len(pcm) + frameBytes - 1) / frameBytes
	out := growOpusEncodeBuf(nil, numFrames)

	for offset := 0; offset < len(pcm); {
		remFrames := (len(pcm) - offset + frameBytes - 1) / frameBytes
		out = growOpusEncodeBuf(out, remFrames)
		tail := out[len(out):cap(out)]
		var written C.size_t
		var frames C.size_t
		rc := C.encode_pcm_48k_batch(
			enc,
			(*C.uchar)(unsafe.Pointer(&pcm[offset])),
			C.size_t(len(pcm)-offset),
			C.int(channels),
			C.size_t(opusMaxBatchFrames),
			(*C.uchar)(unsafe.Pointer(&tail[0])),
			C.size_t(len(tail)),
			&written,
			&frames,
		)
		runtime.KeepAlive(pcm)
		runtime.KeepAlive(out)
		if rc != 0 {
			return nil, fmt.Errorf("opus_encode failed: code %d", int(rc))
		}
		if frames == 0 {
			return nil, errors.New("opus: batch encode produced zero frames")
		}
		out = out[:len(out)+int(written)]
		offset += int(frames) * frameBytes
	}
	return trimOpusOutput(out), nil
}

func (e *cgoOpusEncoder) EncodeFloat32_24kMono(samples []float32, gain float64) ([]byte, error) {
	if len(samples) == 0 {
		return nil, errors.New("opus: empty float32 buffer")
	}

	enc, err := e.acquire(chibiOpusSampleRate, opusMonoChannels, C.OPUS_APPLICATION_VOIP, defaultOpusBitrate24kMono)
	if err != nil {
		return nil, err
	}
	defer e.release(chibiOpusSampleRate, opusMonoChannels, enc)

	fGain := float32(0)
	if gain > 0 && !math.IsNaN(gain) && !math.IsInf(gain, 0) {
		fGain = float32(gain)
	}

	numFrames := (len(samples) + opusFrameSamples24k - 1) / opusFrameSamples24k
	out := growOpusEncodeBuf(nil, numFrames)

	for sampleOffset := 0; sampleOffset < len(samples); {
		remFrames := (len(samples) - sampleOffset + opusFrameSamples24k - 1) / opusFrameSamples24k
		out = growOpusEncodeBuf(out, remFrames)
		tail := out[len(out):cap(out)]
		var written C.size_t
		var frames C.size_t
		rc := C.encode_f32_24k_mono_batch(
			enc,
			(*C.float)(unsafe.Pointer(&samples[sampleOffset])),
			C.size_t(len(samples)-sampleOffset),
			C.float(fGain),
			C.size_t(opusMaxBatchFrames),
			(*C.uchar)(unsafe.Pointer(&tail[0])),
			C.size_t(len(tail)),
			&written,
			&frames,
		)
		runtime.KeepAlive(samples)
		runtime.KeepAlive(out)
		if rc != 0 {
			return nil, fmt.Errorf("opus_encode_float failed: code %d", int(rc))
		}
		if frames == 0 {
			return nil, errors.New("opus: float32 batch encode produced zero frames")
		}
		out = out[:len(out)+int(written)]
		sampleOffset += int(frames) * opusFrameSamples24k
	}
	return trimOpusOutput(out), nil
}
