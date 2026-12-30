package opusenc

import "errors"

const (
	// MonoChannels is the mono channel count used across voicett TTS and voice pipelines.
	MonoChannels = 1
	// DefaultBitrate is the 24 kbps mono VOIP target bitrate shared across workers and rescalers.
	DefaultBitrate = 24000
	// DefaultComplexity is the libopus encoder complexity tuned for low-CPU speech synthesis.
	DefaultComplexity = 3
	// MaxPacketBytes is the upper bound for a single encoded Opus packet.
	MaxPacketBytes = 4000
)

// ErrUnsupported is returned when built without CGO or with the noopus build tag.
var ErrUnsupported = errors.New("opusenc: libopus CGO support disabled")
