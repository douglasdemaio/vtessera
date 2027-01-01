package auth

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasdemaio/vtessera/internal/domain"
	"github.com/douglasdemaio/vtessera/internal/store"
	"github.com/mr-tron/base58"
)

func newService(t *testing.T, opts ...Option) (*Service, ed25519.PrivateKey, string) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "vtessera.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(st, secret, opts...)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return svc, priv, base58.Encode(pub)
}

func sign(t *testing.T, priv ed25519.PrivateKey, challenge domain.Challenge) string {
	t.Helper()
	sig := ed25519.Sign(priv, Message(challenge.ID, challenge.AgentID, challenge.Nonce))
	return base64.StdEncoding.EncodeToString(sig)
}

type purgeCall struct {
	before time.Time
	limit  int
}

type challengeSweepStore struct {
	purgeCalls chan purgeCall
}

func (s *challengeSweepStore) CreateChallenge(context.Context, domain.Challenge) error {
	return nil
}

func (s *challengeSweepStore) ConsumeChallenge(context.Context, string, time.Time) (domain.Challenge, error) {
	return domain.Challenge{}, domain.ErrNotFound
}

func (s *challengeSweepStore) DeleteExpiredChallenges(_ context.Context, before time.Time, limit int) (int64, error) {
	select {
	case s.purgeCalls <- purgeCall{before: before, limit: limit}:
	default:
	}
	return 0, nil
}

var benchmarkMessageResult []byte

func BenchmarkMessage(b *testing.B) {
	const challengeID = "5f6a1f2e-9c3d-4b8a-a1e7-0d2c64b9f811"
	const agentID = "BwrsnX8kdRwMTnbjqdd44Kattm7gq6TN2UfbnQYtTCzw"
	const nonce = "hClVb71Myh1/4bWvlSwLO+/LSBH3rII5Ag4nAymeD6I="
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchmarkMessageResult = Message(challengeID, agentID, nonce)
	}
}

func TestChallengeResponseIssuesSession(t *testing.T) {
	ctx := context.Background()
	svc, priv, agentID := newService(t)

	challenge, err := svc.IssueChallenge(ctx, agentID)
	if err != nil {
		t.Fatalf("issue challenge: %v", err)
	}
	if challenge.AgentID != agentID || challenge.Nonce == "" {
		t.Errorf("challenge = %+v, want agent %s with a nonce", challenge, agentID)
	}
	if !challenge.ExpiresAt.After(time.Now()) {
		t.Error("challenge must not be expired on issue")
	}

	session, err := svc.Redeem(ctx, challenge.ID, sign(t, priv, challenge))
	if err != nil {
		t.Fatalf("redeem: %v", err)
	}
	if session.AgentID != agentID {
		t.Errorf("session agent = %s, want %s", session.AgentID, agentID)
	}
	got, err := svc.Authenticate("Bearer " + session.Token)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if got != agentID {
		t.Errorf("authenticated agent = %s, want %s", got, agentID)
	}
}

func TestChallengeIsSingleUse(t *testing.T) {
	ctx := context.Background()
	svc, priv, agentID := newService(t)
	challenge, err := svc.IssueChallenge(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	signature := sign(t, priv, challenge)
	if _, err := svc.Redeem(ctx, challenge.ID, signature); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Redeem(ctx, challenge.ID, signature); !errors.Is(err, domain.ErrStale) {
		t.Errorf("replay = %v, want ErrStale", err)
	}
}

func TestRedeemRejectsWrongSigner(t *testing.T) {
	ctx := context.Background()
	svc, _, agentID := newService(t)
	challenge, err := svc.IssueChallenge(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	_, otherPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Redeem(ctx, challenge.ID, sign(t, otherPriv, challenge)); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("foreign key = %v, want ErrInvalidSignature", err)
	}
}

func TestRedeemRejectsGarbageSignature(t *testing.T) {
	ctx := context.Background()
	svc, _, agentID := newService(t)
	challenge, err := svc.IssueChallenge(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Redeem(ctx, challenge.ID, "!!!not base64!!!"); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("garbage signature = %v, want ErrInvalidSignature", err)
	}
}

func TestIssueChallengeRejectsBadPublicKey(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newService(t)
	for _, bad := range []string{"", "not-base58-!!", base58.Encode(make([]byte, 31))} {
		if _, err := svc.IssueChallenge(ctx, bad); err == nil {
			t.Errorf("IssueChallenge(%q) = nil error, want rejection", bad)
		}
	}
}

func TestSessionRejectsForeignAndExpiredTokens(t *testing.T) {
	ctx := context.Background()
	svc, priv, agentID := newService(t)
	challenge, err := svc.IssueChallenge(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	session, err := svc.Redeem(ctx, challenge.ID, sign(t, priv, challenge))
	if err != nil {
		t.Fatal(err)
	}

	other, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	otherSvc, err := New(nil, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := otherSvc.Authenticate("Bearer " + session.Token); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("foreign secret = %v, want ErrSessionInvalid", err)
	}
	for _, header := range []string{"", "Bearer", "Bearer ", "Basic " + session.Token, session.Token} {
		if _, err := svc.Authenticate(header); !errors.Is(err, ErrSessionInvalid) {
			t.Errorf("header %q = %v, want ErrSessionInvalid", header, err)
		}
	}
}

func TestSessionExpires(t *testing.T) {
	ctx := context.Background()
	svc, priv, agentID := newService(t)
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	challenge, err := svc.IssueChallenge(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	session, err := svc.Redeem(ctx, challenge.ID, sign(t, priv, challenge))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate("Bearer " + session.Token); err != nil {
		t.Fatalf("fresh session must authenticate: %v", err)
	}
	svc.now = func() time.Time { return now.Add(2 * time.Hour) }
	if _, err := svc.Authenticate("Bearer " + session.Token); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("expired session = %v, want ErrSessionInvalid", err)
	}
}

func TestConfiguredTTLsSetChallengeAndSessionExpiry(t *testing.T) {
	const (
		challengeTTL = 2 * time.Minute
		sessionTTL   = 10 * time.Minute
	)
	ctx := context.Background()
	svc, priv, agentID := newService(t, WithChallengeTTL(challengeTTL), WithSessionTTL(sessionTTL))
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	challenge, err := svc.IssueChallenge(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if want := now.Add(challengeTTL); !challenge.ExpiresAt.Equal(want) {
		t.Errorf("challenge expiry = %s, want %s", challenge.ExpiresAt, want)
	}
	session, err := svc.Redeem(ctx, challenge.ID, sign(t, priv, challenge))
	if err != nil {
		t.Fatal(err)
	}
	if want := now.Add(sessionTTL); !session.ExpiresAt.Equal(want) {
		t.Errorf("session expiry = %s, want %s", session.ExpiresAt, want)
	}

	now = now.Add(sessionTTL + time.Second)
	if _, err := svc.Authenticate("Bearer " + session.Token); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("session beyond configured TTL = %v, want ErrSessionInvalid", err)
	}
}

func TestNewRejectsShortSecret(t *testing.T) {
	if _, err := New(nil, []byte("too short")); !errors.Is(err, ErrSecretTooShort) {
		t.Errorf("short secret = %v, want ErrSecretTooShort", err)
	}
}

func TestChallengeExpiry(t *testing.T) {
	ctx := context.Background()
	svc, priv, agentID := newService(t)
	svc.now = func() time.Time { return time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC) }
	challenge, err := svc.IssueChallenge(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	signature := sign(t, priv, challenge)
	svc.now = func() time.Time { return challenge.ExpiresAt.Add(time.Second) }
	if _, err := svc.Redeem(ctx, challenge.ID, signature); !errors.Is(err, domain.ErrStale) {
		t.Errorf("expired challenge = %v, want ErrStale", err)
	}
}

// Issuing a challenge takes no session, so the purge is what bounds the one table
// an anonymous caller can grow. It must take every expired row, across more than
// one batch, and leave a live challenge redeemable.
func TestPurgeRemovesExpiredChallengesAndKeepsLiveOnes(t *testing.T) {
	ctx := context.Background()
	svc, priv, agentID := newService(t)
	start := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return start }
	stale := purgeBatch + 5
	var first domain.Challenge
	for i := 0; i < stale; i++ {
		c, err := svc.IssueChallenge(ctx, agentID)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = c
		}
	}

	svc.now = func() time.Time { return start.Add(defaultTTL + time.Second) }
	live, err := svc.IssueChallenge(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	purged, err := svc.PurgeExpired(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if purged != int64(stale) {
		t.Errorf("purged = %d, want every one of the %d expired challenges", purged, stale)
	}
	if _, err := svc.Redeem(ctx, first.ID, sign(t, priv, first)); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("redeeming a purged challenge = %v, want ErrNotFound", err)
	}
	if _, err := svc.Redeem(ctx, live.ID, sign(t, priv, live)); err != nil {
		t.Errorf("the purge took a live challenge: %v", err)
	}
	if again, err := svc.PurgeExpired(ctx); err != nil || again != 0 {
		t.Errorf("second purge = %d, %v, want nothing left to take", again, err)
	}
}

func TestChallengeSweeperPurgesOnTickAndStopsWithContext(t *testing.T) {
	st := &challengeSweepStore{purgeCalls: make(chan purgeCall, 1)}
	svc, err := New(st, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.RunChallengeSweeper(ctx, time.Millisecond)
	}()

	select {
	case call := <-st.purgeCalls:
		if !call.before.Equal(now) {
			t.Errorf("purge cutoff = %s, want %s", call.before, now)
		}
		if call.limit != purgeBatch {
			t.Errorf("purge limit = %d, want %d", call.limit, purgeBatch)
		}
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("challenge sweeper did not purge on its first tick")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("challenge sweeper did not stop after context cancellation")
	}
}
