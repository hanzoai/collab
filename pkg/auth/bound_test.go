package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"hanzo.ai/authz"
)

func TestSetOlderThanTheBoundIsNotServed(t *testing.T) {
	key := newMLDSA(t)
	good := akpServer(t, "good", key.PublicKey())
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "iam down", http.StatusServiceUnavailable)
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
	down.Store(true)

	age := func(d time.Duration) {
		v.mu.Lock()
		v.fetched = time.Now().Add(-d)
		v.mu.Unlock()
	}

	age(2 * v.ttl)
	if _, err := v.Verify(context.Background(), signMLDSA(t, key, "good")); err != nil {
		t.Fatalf("a set past the TTL and inside the bound is refused while IAM is down: %v", err)
	}
	age(v.maxStale() + time.Second)
	if _, err := v.Verify(context.Background(), signMLDSA(t, key, "good")); err == nil {
		t.Fatal("a set older than the bound verified a token while IAM is down")
	}

	down.Store(false)
	if _, err := v.Verify(context.Background(), signMLDSA(t, key, "good")); err != nil {
		t.Fatalf("a successful fetch does not serve again: %v", err)
	}
}

func TestBoundIsFourTTLsAndAtLeastAnHour(t *testing.T) {
	v := New("http://jwks.invalid", testIssuer)
	if v.maxStale() != time.Hour {
		t.Fatalf("maxStale %v with a %v TTL, want 1h", v.maxStale(), v.ttl)
	}
	v.ttl = 30 * time.Minute
	if v.maxStale() != 2*time.Hour {
		t.Fatalf("maxStale %v with a %v TTL, want 4 TTLs", v.maxStale(), v.ttl)
	}
}

func TestOnlyTheConfiguredIssuerIsAccepted(t *testing.T) {
	key := newMLDSA(t)
	srv := akpServer(t, "k1", key.PublicKey())
	v := New(srv.URL, testIssuer)

	forge := func(iss string) string {
		tok := jwt.NewWithClaims(authz.SigningMethodMLDSA65, &Claims{
			Owner:            "hanzo",
			RegisteredClaims: jwt.RegisteredClaims{Issuer: iss, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		})
		tok.Header["kid"] = "k1"
		raw, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if _, err := v.Verify(context.Background(), forge(testIssuer)); err != nil {
		t.Fatalf("the configured issuer is refused: %v", err)
	}
	for _, iss := range []string{"", "https://elsewhere.example", testIssuer + "/", "https://iam.TEST"} {
		if _, err := v.Verify(context.Background(), forge(iss)); err == nil {
			t.Fatalf("iss %q accepted by a verifier pinned to %q", iss, testIssuer)
		}
	}
}
