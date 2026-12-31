package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/liria24/voicett/internal/bot"
	"github.com/liria24/voicett/internal/server"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/supervisor"
)

func TestMapBotAdminErrorSentinelsAndMasking(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		in          error
		wantTarget  error
		wantExact   string
		mustNotLeak string
	}{
		{
			name:        "studio forbidden masks internal detail",
			in:          fmt.Errorf("%w: workspace ws_secret owned by usr_other", bot.ErrStudioForbidden),
			wantTarget:  server.ErrForbidden,
			wantExact:   "access denied",
			mustNotLeak: "ws_secret",
		},
		{name: "feedback not found", in: bot.ErrFeedbackNotFound, wantTarget: server.ErrNotFound},
		{name: "changelog not found", in: bot.ErrChangelogNotFound, wantTarget: server.ErrNotFound},
		{name: "feature flag not found", in: bot.ErrFeatureFlagNotFound, wantTarget: server.ErrNotFound},
		{name: "studio not found", in: bot.ErrStudioNotFound, wantTarget: server.ErrNotFound},
		{name: "changelog conflict", in: bot.ErrChangelogConflict, wantTarget: server.ErrConflict},
		{name: "studio conflict", in: bot.ErrStudioConflict, wantTarget: server.ErrConflict},
		{name: "presence rate limited", in: bot.ErrPresenceRateLimited, wantTarget: server.ErrTooManyRequests},
		{name: "official server unavailable", in: bot.ErrOfficialServerUnavailable, wantTarget: server.ErrServiceUnavailable},
		{name: "invalid feedback status", in: bot.ErrInvalidFeedbackStatus, wantTarget: server.ErrBadRequest},
		{name: "changelog bad request", in: bot.ErrChangelogBadRequest, wantTarget: server.ErrBadRequest},
		{name: "official server bad request", in: bot.ErrOfficialServerBadRequest, wantTarget: server.ErrBadRequest},
		{name: "presence bad request", in: bot.ErrPresenceBadRequest, wantTarget: server.ErrBadRequest},
		{name: "feature flag bad request", in: bot.ErrFeatureFlagBadRequest, wantTarget: server.ErrBadRequest},
		{name: "studio bad request", in: bot.ErrStudioBadRequest, wantTarget: server.ErrBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := mapBotAdminError(tc.in)
			if !errors.Is(got, tc.wantTarget) {
				t.Fatalf("mapBotAdminError(%v) = %v, want errors.Is(_, %v)", tc.in, got, tc.wantTarget)
			}
			if tc.wantExact != "" && got.Error() != tc.wantExact {
				t.Fatalf("error message = %q, want %q", got.Error(), tc.wantExact)
			}
			if tc.mustNotLeak != "" && strings.Contains(got.Error(), tc.mustNotLeak) {
				t.Fatalf("error message leaked %q: %q", tc.mustNotLeak, got.Error())
			}
		})
	}

	unmapped := errors.New("unexpected db error")
	if got := mapBotAdminError(unmapped); !errors.Is(got, unmapped) {
		t.Fatalf("expected unmapped error returned unchanged, got %v", got)
	}
}

func TestDecodeJSONPayloadAndBuildServerHandlersWiring(t *testing.T) {
	t.Parallel()

	type sampleReq struct {
		Name string `json:"name"`
	}
	parsed, err := decodeJSONPayload[sampleReq]([]byte(`{"name":"voicett"}`))
	if err != nil || parsed.Name != "voicett" {
		t.Fatalf("decodeJSONPayload valid: got %+v err=%v", parsed, err)
	}
	if _, err := decodeJSONPayload[sampleReq]([]byte(`{bad json`)); !errors.Is(err, server.ErrBadRequest) {
		t.Fatalf("expected server.ErrBadRequest for malformed JSON, got %v", err)
	}

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	voiceBot := bot.NewBot(bot.Config{
		Voicevox: bot.VoicevoxConfig{Mode: speech.VoicevoxModeRemote},
	}, st, nil, nil)
	defer func() { _ = voiceBot.Shutdown(ctx) }()

	// Every handler slot on server.Handlers must be wired non-nil by buildServerHandlers.
	h := buildServerHandlers(voiceBot)
	rv := reflect.ValueOf(h)
	rt := rv.Type()
	for i := range rv.NumField() {
		if rv.Field(i).IsNil() {
			t.Errorf("buildServerHandlers left server.Handlers.%s nil", rt.Field(i).Name)
		}
	}

	// Handoff invariant: voiceBot must shut down strictly BEFORE httpMod (/health stays alive while draining).
	httpMod := server.NewServer(server.Config{
		ShutdownPriority: supervisor.ShutdownPriorityDispatcher,
	}, nil, nil)
	if voiceBot.ShutdownPriority() >= httpMod.ShutdownPriority() {
		t.Fatalf("handoff shutdown invariant violated: voiceBot priority (%d) must be < httpMod priority (%d)",
			voiceBot.ShutdownPriority(), httpMod.ShutdownPriority())
	}
}
