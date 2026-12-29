package claudelogin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	clientID = "clid_test"
	secret   = "secret-0000"
	redirect = "https://admin.example/login/callback"
)

// claude stands for auth.claude.com and for the host of the signing keys.
type claude struct {
	t   *testing.T
	key *ecdsa.PrivateKey
	kid string // of the key in the key set

	token  func(claims map[string]any) string // makes the ID token; signed by default
	claims map[string]any                     // changes to the claims
	fail   string                             // answer of the token endpoint instead, with status 400
	asked  map[string]string                  // the last token request
}

func b64(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

// sign makes a JWT with ES256.
func sign(t *testing.T, key *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	input := b64(h) + "." + b64(c)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + b64(append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...))
}

func (f *claude) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /keys":
		point, err := f.key.PublicKey.Bytes()
		if err != nil {
			f.t.Fatal(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{
			map[string]string{"kty": "RSA", "kid": f.kid, "n": "AQAB", "e": "AQAB"},
			map[string]string{"kty": "EC", "crv": "P-256", "kid": f.kid, "alg": "ES256", "x": b64(point[1:33]), "y": b64(point[33:])},
		}})
	case "POST /token":
		if r.Header.Get("Content-Type") != "application/json" {
			f.t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
		}
		f.asked = map[string]string{}
		if err := json.NewDecoder(r.Body).Decode(&f.asked); err != nil {
			f.t.Error(err)
		}
		if f.fail != "" {
			http.Error(w, f.fail, http.StatusBadRequest)
			return
		}
		claims := map[string]any{
			"iss": issuer, "sub": "person-1", "aud": clientID, "nonce": f.asked["nonce-for-test"],
			"iat": time.Now().Unix(), "nbf": time.Now().Unix(), "exp": time.Now().Add(10 * time.Minute).Unix(),
		}
		for name, value := range f.claims {
			claims[name] = value
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": f.token(claims)})
	default:
		f.t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

// start returns a client of a fake Claude, an attempt, and the callback that
// Claude would send for it.
func start(t *testing.T) (*claude, *Client, Attempt, url.Values) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &claude{t: t, key: key, kid: "key-1"}
	f.token = func(claims map[string]any) string {
		return sign(t, key, map[string]any{"alg": "ES256", "kid": f.kid, "typ": "JWT"}, claims)
	}
	web := httptest.NewServer(f)
	t.Cleanup(web.Close)

	c := New(clientID, secret, redirect)
	c.token, c.keys = web.URL+"/token", web.URL+"/keys"
	a, _ := c.Start()
	f.claims = map[string]any{"nonce": a.Nonce}
	return f, c, a, url.Values{"state": {a.State}, "iss": {issuer}, "code": {"code-1"}}
}

func TestStartAsksClaudeForTheIdentityOnly(t *testing.T) {
	c := New(clientID, secret, redirect)
	a, address := c.Start()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Scheme + "://" + u.Host + u.Path; got != "https://auth.claude.com/oauth/authorize" {
		t.Errorf("address = %q", got)
	}
	challenge := sha256.Sum256([]byte(a.Verifier))
	want := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect}, "scope": {"openid"},
		"state": {a.State}, "nonce": {a.Nonce}, "code_challenge": {b64(challenge[:])}, "code_challenge_method": {"S256"},
	}
	if got := u.Query(); got.Encode() != want.Encode() {
		t.Errorf("query = %v, want %v", got, want)
	}
	if len(a.Verifier) < 43 {
		t.Errorf("the verifier has %d characters, PKCE needs 43", len(a.Verifier))
	}
	if strings.Contains(address, a.Verifier) || strings.Contains(address, secret) {
		t.Error("the address holds a value that must stay on the server")
	}
	if b, _ := c.Start(); b == a {
		t.Error("two attempts have the same values")
	}
}

func TestFinishReturnsTheSubject(t *testing.T) {
	f, c, a, callback := start(t)
	subject, err := c.Finish(context.Background(), a, callback)
	if err != nil || subject != "person-1" {
		t.Fatalf("Finish = %q, %v", subject, err)
	}
	want := map[string]string{
		"grant_type": "authorization_code", "code": "code-1", "code_verifier": a.Verifier,
		"redirect_uri": redirect, "client_id": clientID, "client_secret": secret,
	}
	for name, value := range want {
		if f.asked[name] != value {
			t.Errorf("token request: %s = %q, want %q", name, f.asked[name], value)
		}
	}
	if len(f.asked) != len(want) {
		t.Errorf("token request has other fields: %v", f.asked)
	}
}

func TestFinishRefusesACallbackThatIsNotItsOwn(t *testing.T) {
	tests := []struct {
		name   string
		change func(a *Attempt, callback url.Values)
		denied bool
	}{
		{"another state", func(_ *Attempt, q url.Values) { q.Set("state", "other") }, false},
		{"no state", func(_ *Attempt, q url.Values) { q.Del("state") }, false},
		{"no stored attempt", func(a *Attempt, q url.Values) { *a = Attempt{}; q.Del("state") }, false},
		{"another issuer", func(_ *Attempt, q url.Values) { q.Set("iss", "https://auth.claude.com") }, false},
		{"no issuer", func(_ *Attempt, q url.Values) { q.Del("iss") }, false},
		{"no code", func(_ *Attempt, q url.Values) { q.Del("code") }, false},
		{"declined", func(_ *Attempt, q url.Values) { q.Del("code"); q.Set("error", "access_denied") }, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f, c, a, callback := start(t)
			test.change(&a, callback)
			subject, err := c.Finish(context.Background(), a, callback)
			if err == nil || subject != "" {
				t.Fatalf("Finish = %q, %v", subject, err)
			}
			if errors.Is(err, ErrNotApproved) != test.denied {
				t.Errorf("error = %v", err)
			}
			if f.asked != nil {
				t.Error("the code was sent to the token endpoint")
			}
		})
	}
}

func TestFinishRefusesAnIDTokenThatFailsACheck(t *testing.T) {
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	unsigned := func(header map[string]any) func(*testing.T, *claude) {
		return func(t *testing.T, f *claude) {
			f.token = func(claims map[string]any) string {
				h, _ := json.Marshal(header)
				c, _ := json.Marshal(claims)
				return b64(h) + "." + b64(c) + "." + b64(make([]byte, 64))
			}
		}
	}
	algorithm := func(alg string) func(*testing.T, *claude) {
		return func(t *testing.T, f *claude) {
			f.token = func(claims map[string]any) string {
				return sign(t, f.key, map[string]any{"alg": alg, "kid": f.kid}, claims)
			}
		}
	}
	claim := func(name string, value any) func(*testing.T, *claude) {
		return func(_ *testing.T, f *claude) { f.claims[name] = value }
	}
	tests := map[string]func(*testing.T, *claude){
		"signed by another key": func(t *testing.T, f *claude) {
			f.token = func(claims map[string]any) string {
				return sign(t, other, map[string]any{"alg": "ES256", "kid": f.kid}, claims)
			}
		},
		"changed after signing": func(t *testing.T, f *claude) {
			signed := f.token
			f.token = func(claims map[string]any) string {
				parts := strings.Split(signed(claims), ".")
				claims["sub"] = "person-2"
				changed, _ := json.Marshal(claims)
				return parts[0] + "." + b64(changed) + "." + parts[2]
			}
		},
		"no algorithm, no signature": unsigned(map[string]any{"alg": "none", "kid": "key-1"}),
		// A right signature under a header that names another algorithm.
		"no algorithm":      algorithm("none"),
		"another algorithm": algorithm("RS256"),
		"unknown key": func(t *testing.T, f *claude) {
			f.token = func(claims map[string]any) string {
				return sign(t, f.key, map[string]any{"alg": "ES256", "kid": "key-0"}, claims)
			}
		},
		"no key id": func(t *testing.T, f *claude) {
			f.token = func(claims map[string]any) string { return sign(t, f.key, map[string]any{"alg": "ES256"}, claims) }
		},
		"not a JWT":       func(_ *testing.T, f *claude) { f.token = func(map[string]any) string { return "id-token" } },
		"another issuer":  claim("iss", "https://auth.claude.com"),
		"another app":     claim("aud", "clid_other"),
		"two apps":        claim("aud", []string{clientID, "clid_other"}),
		"expired":         claim("exp", time.Now().Add(-time.Second).Unix()),
		"no expiry":       claim("exp", nil),
		"not yet valid":   claim("nbf", time.Now().Add(5*time.Minute).Unix()),
		"another sign-in": claim("nonce", "other"),
		"no nonce":        claim("nonce", nil),
		"no subject":      claim("sub", ""),
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			f, c, a, callback := start(t)
			change(t, f)
			if subject, err := c.Finish(context.Background(), a, callback); err == nil || subject != "" {
				t.Fatalf("Finish = %q, %v", subject, err)
			}
		})
	}
}

func TestFinishAcceptsTheAudienceAsAList(t *testing.T) {
	f, c, a, callback := start(t)
	f.claims["aud"] = []string{clientID}
	if subject, err := c.Finish(context.Background(), a, callback); err != nil || subject != "person-1" {
		t.Fatalf("Finish = %q, %v", subject, err)
	}
}

func TestErrorsHoldNoSecrets(t *testing.T) {
	f, c, a, callback := start(t)
	f.fail = `{"error":"invalid_grant","error_description":"code code-1 of ` + secret + ` was used"}`
	_, err := c.Finish(context.Background(), a, callback)
	if err == nil || !strings.Contains(err.Error(), "status 400 (invalid_grant)") {
		t.Fatalf("error = %v", err)
	}
	for _, hidden := range []string{secret, "code-1", a.Verifier} {
		if strings.Contains(err.Error(), hidden) {
			t.Errorf("the error holds %q: %v", hidden, err)
		}
	}
}

func TestTheSecretIsNotSentAfterARedirect(t *testing.T) {
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = r.URL.String() + string(body)
	}))
	defer other.Close()
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer moved.Close()

	_, c, a, callback := start(t)
	c.token = moved.URL
	if _, err := c.Finish(context.Background(), a, callback); err == nil {
		t.Fatal("a redirect was followed")
	}
	if got != "" {
		t.Errorf("another host got %q", got)
	}
}
