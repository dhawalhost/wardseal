package auth

import (
	"context"
	"sync"
	"testing"
	"time"
)

// barrierAuthorizationCodeRepository forces concurrent token exchanges to observe
// the same authorization code before either request can delete it.
type barrierAuthorizationCodeRepository struct {
	mu      sync.Mutex
	code    authorizationCode
	gets    int
	release chan struct{}
	deleted int
}

func newBarrierAuthorizationCodeRepository(code authorizationCode) *barrierAuthorizationCodeRepository {
	return &barrierAuthorizationCodeRepository{
		code:    code,
		release: make(chan struct{}),
	}
}

func (r *barrierAuthorizationCodeRepository) Save(ctx context.Context, code authorizationCode) error {
	r.mu.Lock()
	r.code = code
	r.mu.Unlock()
	return nil
}

func (r *barrierAuthorizationCodeRepository) Get(ctx context.Context, code string) (authorizationCode, bool, error) {
	r.mu.Lock()
	entry := r.code
	found := entry.Code == code
	r.gets++
	if r.gets == 2 {
		close(r.release)
	}
	r.mu.Unlock()

	select {
	case <-r.release:
		return entry, found, nil
	case <-ctx.Done():
		return authorizationCode{}, false, ctx.Err()
	}
}

func (r *barrierAuthorizationCodeRepository) Delete(ctx context.Context, code string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deleted++
	return nil
}

func TestAuthorizationCodeCannotBeExchangedConcurrently(t *testing.T) {
	as := newTestService(t)
	ctx := contextWithTenant(t, "admin-system")

	verifier := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNO1234567890abcd"
	code := authorizationCode{
		Code:                "concurrent-code",
		ClientID:             "test-client",
		RedirectURI:           "https://app.wardseal.com/callback",
		Scope:                 "profile",
		TenantID:              "admin-system",
		UserID:                "user-123",
		CodeChallenge:          pkceChallenge(verifier),
		CodeChallengeMethod:    "S256",
		ExpiresAt:              time.Now().Add(5 * time.Minute),
	}
	repo := newBarrierAuthorizationCodeRepository(code)
	as.codeStore = repo

	req := TokenRequest{
		GrantType:    "authorization_code",
		Code:         code.Code,
		RedirectURI:  code.RedirectURI,
		ClientID:     code.ClientID,
		CodeVerifier: verifier,
	}

	type result struct {
		response TokenResponse
		err      error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			response, err := as.Token(ctx, req)
			results <- result{response: response, err: err}
		}()
	}
	wg.Wait()
	close(results)

	successes := 0
	for result := range results {
		if result.err == nil && result.response.AccessToken != "" {
			successes++
		}
	}

	if successes != 1 {
		t.Fatalf("authorization code must be redeemable once; concurrent exchanges succeeded %d times, want exactly 1", successes)
	}
}
