package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testSigner = "arn:aws:elasticloadbalancing:ap-northeast-1:123456789012:loadbalancer/app/acron/abc"

// fakeALB signs JWTs as an ALB does and serves its public key.
type fakeALB struct {
	key   *ecdsa.PrivateKey
	keys  *httptest.Server
	fetch int
}

func newFakeALB(t *testing.T) *fakeALB {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeALB{key: k}
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	f.keys = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/kid-1" {
			http.NotFound(w, r)
			return
		}
		f.fetch++
		pem.Encode(w, &pem.Block{Type: "PUBLIC KEY", Bytes: der})
	}))
	t.Cleanup(f.keys.Close)
	return f
}

// jwt is a JWT of the ALB: the header and the claims given, signed (with the
// padding the ALB leaves in when pad).
func (f *fakeALB) jwt(t *testing.T, head, claims map[string]any, pad bool) string {
	t.Helper()
	enc := base64.RawURLEncoding.EncodeToString
	if pad {
		enc = base64.URLEncoding.EncodeToString
	}
	hb, _ := json.Marshal(head)
	cb, _ := json.Marshal(claims)
	signing := enc(hb) + "." + enc(cb)
	sum := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, f.key, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + enc(sig)
}

func (f *fakeALB) verifier() *albVerifier {
	v := newALBVerifier("ap-northeast-1", testSigner)
	v.keyURL = func(kid string) string { return f.keys.URL + "/" + kid }
	return v
}

func goodHead() map[string]any {
	return map[string]any{"alg": "ES256", "kid": "kid-1", "signer": testSigner, "exp": time.Now().Add(time.Minute).Unix()}
}

func TestALBVerify(t *testing.T) {
	f := newFakeALB(t)
	v := f.verifier()
	ctx := context.Background()
	claims := map[string]any{"email": "Alice@Example.com", "exp": time.Now().Add(time.Minute).Unix()}
	for _, pad := range []bool{false, true} {
		email, err := v.verify(ctx, f.jwt(t, goodHead(), claims, pad))
		if err != nil || email != "alice@example.com" {
			t.Errorf("pad %v: %q, %v", pad, email, err)
		}
	}
	// A verified address, as a boolean or as a string, is taken.
	for _, ev := range []any{true, "true"} {
		c := map[string]any{"email": "bob@example.com", "email_verified": ev, "exp": time.Now().Add(time.Minute).Unix()}
		if email, err := v.verify(ctx, f.jwt(t, goodHead(), c, false)); err != nil || email != "bob@example.com" {
			t.Errorf("email_verified %v: %q, %v", ev, email, err)
		}
	}
	if f.fetch != 1 {
		t.Errorf("the key was fetched %d times, want once", f.fetch)
	}
	with := func(k string, v any) map[string]any {
		h := goodHead()
		h[k] = v
		return h
	}
	for name, token := range map[string]string{
		"another signer":               f.jwt(t, with("signer", "arn:aws:elasticloadbalancing:x:1:loadbalancer/app/other/1"), claims, false),
		"another alg":                  f.jwt(t, with("alg", "HS256"), claims, false),
		"expired header":               f.jwt(t, with("exp", time.Now().Add(-time.Second).Unix()), claims, false),
		"expired claims":               f.jwt(t, goodHead(), map[string]any{"email": "a@example.com", "exp": time.Now().Add(-time.Second).Unix()}, false),
		"no email":                     f.jwt(t, goodHead(), map[string]any{"exp": time.Now().Add(time.Minute).Unix()}, false),
		"email not verified":           f.jwt(t, goodHead(), map[string]any{"email": "a@example.com", "email_verified": false, "exp": time.Now().Add(time.Minute).Unix()}, false),
		"email not verified as string": f.jwt(t, goodHead(), map[string]any{"email": "a@example.com", "email_verified": "false", "exp": time.Now().Add(time.Minute).Unix()}, false),
		"a bad kid":                    f.jwt(t, with("kid", "../x"), claims, false),
		"an unknown kid":               f.jwt(t, with("kid", "kid-2"), claims, false),
		"not a JWT":                    "abc",
	} {
		if email, err := v.verify(ctx, token); err == nil {
			t.Errorf("%s: taken as %q", name, email)
		}
	}
	// Changed claims break the signature.
	good := f.jwt(t, goodHead(), claims, false)
	parts := strings.Split(good, ".")
	evil, _ := json.Marshal(map[string]any{"email": "admin@example.com", "exp": time.Now().Add(time.Minute).Unix()})
	parts[1] = base64.RawURLEncoding.EncodeToString(evil)
	if email, err := v.verify(ctx, strings.Join(parts, ".")); err == nil {
		t.Errorf("changed claims taken as %q", email)
	}
}

func TestUsersOfTheALB(t *testing.T) {
	f := newFakeALB(t)
	s, _ := newTestServer()
	s.SetPublic("acron.example.internal", "https://acron.example.internal", true)
	s.SetUsers("ap-northeast-1", testSigner, func(email string) string {
		return map[string]string{"alice@example.com": "write", "dave@example.com": "read"}[email]
	})
	s.alb = f.verifier()
	s.api.Handle("/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	h := s.Handler()
	as := func(email string) string {
		return f.jwt(t, goodHead(), map[string]any{"email": email, "exp": time.Now().Add(time.Minute).Unix()}, true)
	}
	do := func(method, path, data string, header map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Host = "acron.example.internal"
		if data != "" {
			r.Header.Set(albHeader, data)
		}
		for k, v := range header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	fromDashboard := map[string]string{csrfHeader: "1", "Origin": "https://acron.example.internal"}
	for _, tt := range []struct {
		name, method, path, data string
		header                   map[string]string
		want                     int
	}{
		{"a reader sees", "GET", "/api/jobs", as("dave@example.com"), nil, http.StatusTeapot},
		{"a reader runs", "POST", "/api/jobs/x/run", as("dave@example.com"), fromDashboard, http.StatusForbidden},
		{"a writer runs", "POST", "/api/jobs/x/run", as("alice@example.com"), fromDashboard, http.StatusTeapot},
		{"a writer runs without the header of the dashboard", "POST", "/api/jobs/x/run", as("alice@example.com"), nil, http.StatusForbidden},
		{"a writer runs from another origin", "POST", "/api/jobs/x/run", as("alice@example.com"), map[string]string{csrfHeader: "1", "Origin": "https://evil.example"}, http.StatusForbidden},
		{"someone not in the list", "GET", "/api/jobs", as("eve@example.com"), nil, http.StatusForbidden},
		{"a forged identity", "GET", "/api/jobs", "eyJhbGciOiJFUzI1NiJ9.e30.AAAA", nil, http.StatusUnauthorized},
		{"no identity", "GET", "/api/jobs", "", nil, http.StatusUnauthorized},
		{"the token is not taken beside it", "GET", "/api/jobs", "", map[string]string{"Authorization": "Bearer secret"}, http.StatusUnauthorized},
	} {
		if w := do(tt.method, tt.path, tt.data, tt.header); w.Code != tt.want {
			t.Errorf("%s: %d, want %d (%s)", tt.name, w.Code, tt.want, w.Body)
		}
	}
	w := do("GET", "/whoami", as("dave@example.com"), nil)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"kind":"user","name":"dave@example.com","role":"read"}` {
		t.Errorf("whoami: %d %s", w.Code, w.Body)
	}
}
