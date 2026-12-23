package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthEndpoint(t *testing.T) {
	srv := NewServer(Config{}, func() map[string]bool {
		return map[string]bool{"voicett": true, "http": true}
	}, nil)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var resp struct {
		Status  string          `json:"status"`
		Modules map[string]bool `json:"modules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal health: %v", err)
	}
	if resp.Status != "ok" || !resp.Modules["voicett"] || !resp.Modules["http"] {
		t.Fatalf("unexpected health response: %+v", resp)
	}
}

func TestTelemetryEndpointBearerAuth(t *testing.T) {
	// Unconfigured bearer token returns 503.
	srvUnconf := NewServer(Config{}, nil, nil)
	rec503 := httptest.NewRecorder()
	srvUnconf.Handler().ServeHTTP(rec503, httptest.NewRequest(http.MethodGet, "/v1/telemetry", nil))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when bearer token unset, got %d", rec503.Code)
	}

	// Configured token with no provider returns 503 after valid auth.
	srv := NewServer(Config{TelemetryBearerToken: "secret-token"}, nil, nil)
	recNoAuth := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recNoAuth, httptest.NewRequest(http.MethodGet, "/v1/telemetry", nil))
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without Authorization header, got %d", recNoAuth.Code)
	}

	reqBad := httptest.NewRequest(http.MethodGet, "/v1/telemetry", nil)
	reqBad.Header.Set("Authorization", "Bearer wrong-token")
	recBad := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", recBad.Code)
	}

	srv.SetTelemetryProvider(func(_ context.Context) (any, error) {
		return map[string]any{"status": "alive"}, nil
	})
	reqOK := httptest.NewRequest(http.MethodGet, "/v1/telemetry", nil)
	reqOK.Header.Set("Authorization", "Bearer secret-token")
	recOK := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid bearer token, got %d: %s", recOK.Code, recOK.Body.String())
	}
}
