package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"hanzo.ai/authz"
)

func signAs(t *testing.T, iss string) (string, *Verifier) {
	t.Helper()
	key := newMLDSA(t)
	v := New(akpServer(t, "k1", key.PublicKey()).URL, PlatformIssuers...)
	tok := jwt.NewWithClaims(authz.SigningMethodMLDSA65, &Claims{
		Owner:            "hanzo",
		RegisteredClaims: jwt.RegisteredClaims{Issuer: iss, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
	})
	tok.Header["kid"] = "k1"
	raw, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return raw, v
}

func TestPlatformIssuersAreMatchedExactly(t *testing.T) {
	for _, iss := range []string{"https://hanzo.ai", "https://hanzo.id"} {
		raw, v := signAs(t, iss)
		if _, err := v.Verify(context.Background(), raw); err != nil {
			t.Fatalf("platform issuer %q refused: %v", iss, err)
		}
	}
	for _, iss := range []string{
		"", "https://hanzo.ai/acme", "https://hanzo.ai/", "https://hanzo.ai.evil.example",
		"https://hanzo", "https://HANZO.AI", "http://hanzo.ai", "https://hanzo.id/acme",
	} {
		raw, v := signAs(t, iss)
		if _, err := v.Verify(context.Background(), raw); err == nil {
			t.Fatalf("iss %q accepted", iss)
		}
	}
}

func TestNoIssuerAcceptsNothing(t *testing.T) {
	key := newMLDSA(t)
	v := New(akpServer(t, "k1", key.PublicKey()).URL)
	if _, err := v.Verify(context.Background(), signMLDSA(t, key, "k1")); err == nil {
		t.Fatal("a verifier with no issuer accepted a token")
	}
}

func TestAnAnswerWithNoUsableKeyKeepsTheHeldSet(t *testing.T) {
	key := newMLDSA(t)
	good := akpServer(t, "good", key.PublicKey())
	var empty atomic.Bool
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if empty.Load() {
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []authz.JWK{}})
			return
		}
		good.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	v := New(srv.URL, testIssuer)
	v.minRefresh = 0

	if _, err := v.Verify(context.Background(), signMLDSA(t, key, "good")); err != nil {
		t.Fatalf("valid token refused: %v", err)
	}
	empty.Store(true)
	v.mu.Lock()
	v.fetched = time.Now().Add(-2 * v.ttl)
	v.mu.Unlock()

	before := hits.Load()
	if _, err := v.Verify(context.Background(), signMLDSA(t, key, "good")); err != nil {
		t.Fatalf("an empty answer replaced the held set: %v", err)
	}
	if hits.Load() == before {
		t.Fatal("the stale set was not refetched, the test proves nothing")
	}
	v.mu.Lock()
	n := len(v.keys)
	v.fetched = time.Now().Add(-(v.maxStale() + time.Second))
	v.mu.Unlock()
	if n != 1 {
		t.Fatalf("held set has %d keys after an empty answer, want 1", n)
	}
	// An empty answer is a failed read: it does not extend the bound.
	if _, err := v.Verify(context.Background(), signMLDSA(t, key, "good")); err == nil {
		t.Fatal("an empty answer kept a set served past the bound")
	}
}
