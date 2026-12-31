package streamsource

import (
	"context"
	"sync"
	"time"
)

// sharedStubTokenProvider unifies TokenProvider test doubles across Twitch and YouTube tests.
type sharedStubTokenProvider struct {
	mu          sync.Mutex
	tok         AccessToken
	tokens      []string
	err         error
	calls       int
	forceCalls  int
	callOrder   []string
	invalidated []string
	onTokenCall func()
}

func (p *sharedStubTokenProvider) GetAccessToken(_ context.Context, provider, providerAccountID, expectedUserID string, force bool) (AccessToken, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if force {
		p.forceCalls++
	}
	p.callOrder = append(p.callOrder, "token:"+provider+":"+expectedUserID+":"+providerAccountID)
	if p.onTokenCall != nil {
		p.onTokenCall()
	}
	if p.err != nil {
		return AccessToken{}, p.err
	}
	if len(p.tokens) > 0 {
		idx := min(p.calls-1, len(p.tokens)-1)
		return AccessToken{
			Provider:          provider,
			ProviderAccountID: providerAccountID,
			AccessToken:       p.tokens[idx],
			ExpiresAt:         time.Now().Add(time.Hour),
		}, nil
	}
	return p.tok, nil
}

func (p *sharedStubTokenProvider) Invalidate(provider, providerAccountID, expectedUserID string) {
	p.mu.Lock()
	p.invalidated = append(p.invalidated, provider+":"+providerAccountID+":"+expectedUserID)
	p.mu.Unlock()
}

func (p *sharedStubTokenProvider) invalidatedSnapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.invalidated...)
}
