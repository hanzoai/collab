package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"hanzo.ai/authz"
)

var b64 = base64.RawURLEncoding

// testIssuer is the issuer the verifiers under test are pinned to.
const testIssuer = "https://iam.test"

func akpServer(t *testing.T, kid string, pk *mldsa.PublicKey) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []authz.JWK{authz.PublicJWK(kid, pk)}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newMLDSA(t *testing.T) *mldsa.PrivateKey {
	t.Helper()
	sk, err := authz.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return sk
}

func signMLDSA(t *testing.T, sk *mldsa.PrivateKey, kid string) string {
	t.Helper()
	tok := jwt.NewWithClaims(authz.SigningMethodMLDSA65, &Claims{
		Owner:            "hanzo",
		RegisteredClaims: jwt.RegisteredClaims{Issuer: testIssuer, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
	})
	tok.Header["kid"] = kid
	raw, err := tok.SignedString(sk)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// assemble builds a JWS from a header, a payload and a raw signature, so a test
// can state exactly what the verifier is handed.
func assemble(t *testing.T, header map[string]any, payload map[string]any, sig []byte) string {
	t.Helper()
	h, _ := json.Marshal(header)
	p, _ := json.Marshal(payload)
	return b64.EncodeToString(h) + "." + b64.EncodeToString(p) + "." + b64.EncodeToString(sig)
}

func claimsExp() map[string]any {
	return map[string]any{"iss": testIssuer, "owner": "hanzo", "exp": time.Now().Add(time.Hour).Unix()}
}

func TestMLDSA65AcceptedThroughPublishedAKPKey(t *testing.T) {
	sk := newMLDSA(t)
	v := New(akpServer(t, "k1", sk.PublicKey()).URL, testIssuer)
	c, err := v.Verify(context.Background(), signMLDSA(t, sk, "k1"))
	if err != nil {
		t.Fatalf("ML-DSA-65 token refused: %v", err)
	}
	if c.Owner != "hanzo" {
		t.Fatalf("owner = %q", c.Owner)
	}
}

func TestMLDSA65Refusals(t *testing.T) {
	sk := newMLDSA(t)
	other := newMLDSA(t)
	v := New(akpServer(t, "k1", sk.PublicKey()).URL, testIssuer)
	good := signMLDSA(t, sk, "k1")

	// Tamper: change the payload, keep the signature.
	parts := splitJWS(t, good)
	forged := b64.EncodeToString([]byte(`{"owner":"admin","exp":4102444800}`))
	hdr := map[string]any{"alg": "ML-DSA-65", "kid": "k1", "typ": "JWT"}
	sig, _ := b64.DecodeString(parts[2])

	cases := map[string]string{
		"wrong key":         signMLDSA(t, other, "k1"),
		"tampered payload":  parts[0] + "." + forged + "." + parts[2],
		"short signature":   assemble(t, hdr, claimsExp(), sig[:len(sig)-1]),
		"long signature":    assemble(t, hdr, claimsExp(), append(append([]byte{}, sig...), 0)),
		"retired alg name":  assemble(t, map[string]any{"alg": "MLDSA65", "kid": "k1", "typ": "JWT"}, claimsExp(), sig),
		"alg none":          assemble(t, map[string]any{"alg": "none", "kid": "k1", "typ": "JWT"}, claimsExp(), nil),
		"HS256 with pub":    hs256(t, sk, "k1"),
		"no kid":            signMLDSA(t, sk, ""),
		"unknown kid":       signMLDSA(t, sk, "k2"),
		"lowercase alg":     assemble(t, map[string]any{"alg": "ml-dsa-65", "kid": "k1", "typ": "JWT"}, claimsExp(), sig),
		"ES256 header":      assemble(t, map[string]any{"alg": "ES256", "kid": "k1", "typ": "JWT"}, claimsExp(), sig[:64]),
		"empty signature":   assemble(t, hdr, claimsExp(), nil),
		"signed other body": assemble(t, hdr, map[string]any{"owner": "admin", "exp": time.Now().Add(time.Hour).Unix()}, sig),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(context.Background(), raw); err == nil {
				t.Fatal("token accepted")
			}
		})
	}
}

func TestMLDSA65ContextBoundSignatureRefused(t *testing.T) {
	sk := newMLDSA(t)
	v := New(akpServer(t, "k1", sk.PublicKey()).URL, testIssuer)
	hdr := map[string]any{"alg": "ML-DSA-65", "kid": "k1", "typ": "JWT"}
	h, _ := json.Marshal(hdr)
	p, _ := json.Marshal(claimsExp())
	in := b64.EncodeToString(h) + "." + b64.EncodeToString(p)
	sig, err := sk.Sign(nil, []byte(in), &mldsa.Options{Context: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), in+"."+b64.EncodeToString(sig)); err == nil {
		t.Fatal("context-bound signature accepted")
	}
}

func TestJWKMutationsResolveNoKey(t *testing.T) {
	sk := newMLDSA(t)
	base := authz.PublicJWK("k1", sk.PublicKey())
	good := signMLDSA(t, sk, "k1")
	mut := map[string]func(j *authz.JWK){
		"retired kty": func(j *authz.JWK) { j.Kty = "MLDSA" },
		"wrong alg":   func(j *authz.JWK) { j.Alg = "MLDSA65" },
		"missing alg": func(j *authz.JWK) { j.Alg = "" },
		"use enc":     func(j *authz.JWK) { j.Use = "enc" },
		"short pub":   func(j *authz.JWK) { j.Pub = j.Pub[:len(j.Pub)-4] },
		"empty pub":   func(j *authz.JWK) { j.Pub = "" },
		"padded pub":  func(j *authz.JWK) { j.Pub += "=" },
	}
	for name, m := range mut {
		t.Run(name, func(t *testing.T) {
			j := base
			m(&j)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"keys": []authz.JWK{j}})
			}))
			defer srv.Close()
			if _, err := New(srv.URL, testIssuer).Verify(context.Background(), good); err == nil {
				t.Fatal("token accepted through a malformed JWK")
			}
		})
	}
}

// A malformed entry never denies its valid sibling.
func TestBadSiblingDoesNotDenyGoodKey(t *testing.T) {
	sk := newMLDSA(t)
	bad := authz.PublicJWK("bad", sk.PublicKey())
	bad.Alg = "MLDSA65"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []authz.JWK{bad, authz.PublicJWK("k1", sk.PublicKey())}})
	}))
	defer srv.Close()
	if _, err := New(srv.URL, testIssuer).Verify(context.Background(), signMLDSA(t, sk, "k1")); err != nil {
		t.Fatalf("good key denied by a bad sibling: %v", err)
	}
}

func hs256(t *testing.T, sk *mldsa.PrivateKey, kid string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, &Claims{
		Owner:            "hanzo",
		RegisteredClaims: jwt.RegisteredClaims{Issuer: testIssuer, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
	})
	tok.Header["kid"] = kid
	raw, err := tok.SignedString(sk.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func splitJWS(t *testing.T, raw string) [3]string {
	t.Helper()
	var out [3]string
	i, j := -1, -1
	for k := 0; k < len(raw); k++ {
		if raw[k] == '.' {
			if i < 0 {
				i = k
			} else {
				j = k
			}
		}
	}
	out[0], out[1], out[2] = raw[:i], raw[i+1:j], raw[j+1:]
	return out
}

// RS256, ES256 and EdDSA tokens, and RSA/EC/OKP JWKs, are refused: ML-DSA-65 is
// the only signature IAM issues and the only one read.
func TestClassicalTokensAndKeysRefused(t *testing.T) {
	sk := newMLDSA(t)
	v := New(akpServer(t, "k1", sk.PublicKey()).URL, testIssuer)
	sig := make([]byte, 256)
	for _, alg := range []string{"RS256", "RS384", "RS512", "PS256", "ES256", "ES384", "ES512", "EdDSA"} {
		t.Run(alg, func(t *testing.T) {
			raw := assemble(t, map[string]any{"alg": alg, "kid": "k1", "typ": "JWT"}, claimsExp(), sig)
			if _, err := v.Verify(context.Background(), raw); err == nil {
				t.Fatal("classical token accepted")
			}
		})
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ed, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, jwk := range map[string]map[string]any{
		"rsa jwk": {"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": b64.EncodeToString(rk.N.Bytes()), "e": "AQAB"},
		"ec jwk": {"kty": "EC", "kid": "k1", "alg": "ES256", "use": "sig", "crv": "P-256",
			"x": b64.EncodeToString(ek.X.Bytes()), "y": b64.EncodeToString(ek.Y.Bytes())},
		"okp jwk": {"kty": "OKP", "kid": "k1", "alg": "EdDSA", "use": "sig", "crv": "Ed25519",
			"x": b64.EncodeToString(ed)},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{jwk}})
			}))
			defer srv.Close()
			if _, err := New(srv.URL, testIssuer).Verify(context.Background(), signMLDSA(t, sk, "k1")); err == nil {
				t.Fatal("token verified through a classical JWK")
			}
		})
	}
}
