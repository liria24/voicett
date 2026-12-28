package speech

import (
	"context"
	"net/http"
)

type chibiWorkerTTSRequest struct {
	Text       string  `json:"text"`
	VoiceID    string  `json:"voice_id"`
	SpeedScale float64 `json:"speed_scale"`
	PitchScale float64 `json:"pitch_scale"`
	VolumeGain float64 `json:"volume_gain"`
}

func (p *ChibiProvider) prewarmWorker(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer p.activity.begin(p.nowFn, false)()

	wasRunning := p.supervisor.IsRunning()
	gen, err := p.supervisor.ensureRunningGen(ctx)
	if err != nil {
		return err
	}
	if !wasRunning {
		return nil
	}
	if err := p.postWorkerPrewarm(ctx); err != nil {
		if ctx.Err() == nil && isEmbeddedRetryable(err) {
			return p.supervisor.RecoverFromError(ctx, gen)
		}
		return err
	}
	p.supervisor.MarkWorkSucceeded()
	return nil
}

func (p *ChibiProvider) postWorkerPrewarm(ctx context.Context) error {
	req, err := newJSONRequest(ctx, http.MethodPost, "http://unix/v1/prewarm", "chibi /v1/prewarm", nil, "", nil)
	if err != nil {
		return err
	}
	resp, err := p.supervisor.HTTPClient().Do(req)
	if err != nil {
		return &udsTransportError{op: "chibi /v1/prewarm", err: err}
	}
	defer drainAndCloseBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return readHTTPError("chibi /v1/prewarm", resp)
	}
	return nil
}

func (p *ChibiProvider) synthesizeViaWorker(ctx context.Context, text string, norm SynthesisRequest) ([]byte, error) {
	defer p.activity.begin(p.nowFn, true)()

	synthStart := p.nowFn()
	opusBlob, err := p.supervisor.doWithRetry(ctx, func(callCtx context.Context) ([]byte, error) {
		return p.postWorkerTTS(callCtx, text, norm)
	})
	if err != nil {
		return nil, err
	}
	if sink := metricsSinkFromContext(ctx); sink != nil {
		sink.SynthMs = p.nowFn().Sub(synthStart).Milliseconds()
	}
	return opusBlob, nil
}

func (p *ChibiProvider) postWorkerTTS(ctx context.Context, text string, norm SynthesisRequest) ([]byte, error) {
	payload := chibiWorkerTTSRequest{
		Text:       text,
		VoiceID:    norm.VoiceID,
		SpeedScale: norm.SpeedScale,
		PitchScale: norm.PitchScale,
		VolumeGain: EffectiveVolumeGain(norm.VolumePercent),
	}
	opusBlob, _, _, err := postUDSTTS(
		ctx,
		p.supervisor.HTTPClient(),
		"http://unix/v1/tts",
		"chibi /v1/tts",
		payload,
		"application/x-length-prefixed-opus",
		nil,
	)
	return opusBlob, err
}
