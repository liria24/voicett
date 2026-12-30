package oidc

import (
	"context"
	"net/http"
	"testing"

	"github.com/liria24/voicett/internal/testkit"
)

type failAllTransport struct{}

func (failAllTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.Canceled
}

func FuzzVerifierParseToken(f *testing.F) {
	v, err := NewVerifier(Config{
		Issuer:          "https://issuer.example",
		Audience:        "voicett-admin",
		JWKSURL:         "https://issuer.example/.well-known/jwks.json",
		AllowedSubjects: []string{"admin-sub"},
		HTTPClient:      &http.Client{Transport: failAllTransport{}},
	})
	if err != nil {
		f.Fatalf("NewVerifier: %v", err)
	}

	f.Add("")
	f.Add("not.a.jwt")
	f.Add("eyJhbGciOiJFUzI1NiIsImtpZCI6ImsxIn0.eyJpc3MiOiJodHRwczovL2lzc3Vlci5leGFtcGxlIn0.AAAA")
	f.Add("a.b.c.d")
	f.Fuzz(func(t *testing.T, rawToken string) {
		if _, err := v.Verify(context.Background(), rawToken); err == nil {
			t.Fatalf("untrusted fuzz token unexpectedly verified: %q", rawToken)
		}
	})
}

func FuzzDelegationVerify(f *testing.F) {
	_, pubPEM := testkit.GenerateP256Key(f)
	dv, err := NewDelegationVerifier(DelegationConfig{
		Audience:   DefaultStudioOIDCAudience,
		PublicKeys: map[string]string{"k1": pubPEM},
	})
	if err != nil {
		f.Fatalf("NewDelegationVerifier: %v", err)
	}

	f.Add("")
	f.Add("a.b.c")
	f.Add("eyJhbGciOiJFUzI1NiIsInR5cCI6InZvaWNldHQtZGVsZWdhdGlvbitqd3QiLCJraWQiOiJrMSJ9.e30.AAAA")
	f.Fuzz(func(t *testing.T, rawToken string) {
		if _, err := dv.Verify(rawToken); err == nil {
			t.Fatalf("untrusted fuzz delegation token unexpectedly verified: %q", rawToken)
		}
	})
}
