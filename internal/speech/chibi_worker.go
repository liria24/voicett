package speech

import (
	"context"
	"io"
	"net/http"
	"strings"
)

type chibiWorkerTTSRequest struct {
	Text       string  `json:"text"`
	VoiceID    string  `json:"voice_id"`
	SpeedScale float64 `json:"speed_scale"`
	PitchScale float64 `json:"pitch_scale"`
	VolumeGain float64 `json:"volume_gain"`
}

func (p *ChibiProvider) beginWorkerActivity() func() {
	return p.beginWorkerActivityKind(false)
}

func (p *ChibiProvider) beginWorkerSynthActivity() func() {
	return p.beginWorkerActivityKind(true)
}

func (p *ChibiProvider) beginWorkerActivityKind(synth bool) func() {
	now := p.nowFn()
	p.mu.Lock()
	p.inFlight++
	if synth {
		p.synthInFlight++
	}
	p.lastActivity = now
	p.mu.Unlock()
	return func() {
		doneAt := p.nowFn()
		p.mu.Lock()
		if p.inFlight > 0 {
			p.inFlight--
		}
		if synth && p.synthInFlight > 0 {
			p.synthInFlight--
		}
		p.lastActivity = doneAt
		p.mu.Unlock()
	}
}

func (p *ChibiProvider) prewarmWorker(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	endActivity := p.beginWorkerActivity()
	defer endActivity()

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
			if recErr := p.supervisor.RecoverFromError(ctx, gen); recErr != nil {
				return recErr
			}
			return nil
		}
		return err
	}
	p.supervisor.MarkWorkSucceeded()
	return nil
}

func (p *ChibiProvider) postWorkerPrewarm(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/v1/prewarm", nil)
	if err != nil {
		return err
	}
	resp, err := p.supervisor.HTTPClient().Do(req)
	if err != nil {
		return &udsTransportError{op: "chibi /v1/prewarm", err: err}
	}
	defer drainAndCloseBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &udsHTTPError{
			op:     "chibi /v1/prewarm",
			status: resp.StatusCode,
			body:   strings.TrimSpace(string(body)),
		}
	}
	return nil
}

func (p *ChibiProvider) synthesizeViaWorker(ctx context.Context, text string, norm SynthesisRequest) ([]byte, error) {
	endActivity := p.beginWorkerSynthActivity()
	defer endActivity()

	synthStart := p.nowFn()
	gen, err := p.supervisor.ensureRunningGen(ctx)
	if err != nil {
		return nil, err
	}

	opusBlob, err := p.postWorkerTTS(ctx, text, norm)
	if err != nil && ctx.Err() == nil && isEmbeddedRetryable(err) {
		if recErr := p.supervisor.RecoverFromError(ctx, gen); recErr != nil {
			return nil, recErr
		}
		opusBlob, err = p.postWorkerTTS(ctx, text, norm)
	}
	if err != nil {
		return nil, err
	}
	p.supervisor.MarkWorkSucceeded()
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
