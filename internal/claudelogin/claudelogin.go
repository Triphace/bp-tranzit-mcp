// Package claudelogin signs a person in with their Claude account. Anthropic is
// the OpenID provider, and the sign-in is an authorization code flow with PKCE:
// https://platform.claude.com/docs/en/manage-claude/oauth-apps/sign-in-with-claude-flow
//
// It calls the endpoints itself. No SDK covers them, and one ID token needs no
// JWT library.
package claudelogin

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	authorizeURL = "https://auth.claude.com/oauth/authorize"
	tokenURL     = "https://auth.claude.com/v1/oauth/token"
	keysURL      = "https://identity.anthropic.com/users/jwks.json"
	// The issuer differs from the host of the endpoints.
	issuer = "https://identity.anthropic.com/users"

	maxResponse = 256 << 10
)

// ErrNotApproved says that Claude sent the person back without a sign-in. They
// declined, or their account can't approve the request.
var ErrNotApproved = errors.New("the sign-in wasn't approved at Claude")

// Client is an OAuth app, as registered in the Claude Console.
type Client struct {
	id, secret, redirect   string
	authorize, token, keys string
	http                   *http.Client
	now                    func() time.Time
}

// New returns the client of an app that authenticates with a client secret.
// redirectURI must be one that the app has registered.
func New(clientID, clientSecret, redirectURI string) *Client {
	return &Client{
		id: clientID, secret: clientSecret, redirect: redirectURI,
		authorize: authorizeURL, token: tokenURL, keys: keysURL,
		http: &http.Client{
			Timeout: 10 * time.Second,
			// A redirect could send the secret to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now,
	}
}

// Attempt holds the values of one sign-in. They must stay with the browser that
// started it, where only that browser and the server can read them.
type Attempt struct {
	State    string
	Nonce    string
	Verifier string
}

// Start returns a new attempt, and the address at Claude to send the browser to.
// It asks only for the person's identity, not for their name or email address.
func (c *Client) Start() (Attempt, string) {
	a := Attempt{State: rand.Text(), Nonce: rand.Text(), Verifier: rand.Text() + rand.Text()}
	challenge := sha256.Sum256([]byte(a.Verifier))
	query := url.Values{
		"response_type":         {"code"},
		"client_id":             {c.id},
		"redirect_uri":          {c.redirect},
		"scope":                 {"openid"},
		"state":                 {a.State},
		"nonce":                 {a.Nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	return a, c.authorize + "?" + query.Encode()
}

// Finish checks the callback that ends an attempt, and returns the subject: the
// name that Anthropic gives this app for the Claude account that signed in. It
// stays the same for an account. query holds the parameters of the callback.
func (c *Client) Finish(ctx context.Context, a Attempt, query url.Values) (subject string, err error) {
	// The order of the checks is Anthropic's.
	if a.State == "" || subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(a.State)) != 1 {
		return "", errors.New("the callback doesn't belong to this sign-in")
	}
	if query.Get("iss") != issuer {
		return "", errors.New("the callback names another issuer")
	}
	if query.Has("error") {
		return "", ErrNotApproved
	}
	code := query.Get("code")
	if code == "" {
		return "", errors.New("the callback holds no code")
	}

	var answer struct {
		IDToken string `json:"id_token"`
	}
	err = c.call(ctx, http.MethodPost, c.token, map[string]string{
		"grant_type":    "authorization_code",
		"code":          code,
		"code_verifier": a.Verifier,
		"redirect_uri":  c.redirect,
		"client_id":     c.id,
		"client_secret": c.secret,
	}, &answer)
	if err != nil {
		return "", fmt.Errorf("token endpoint: %w", err)
	}
	return c.verify(ctx, answer.IDToken, a.Nonce)
}

// audience is the aud claim, which is a text or a list of texts.
type audience []string

func (a *audience) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*a = audience{one}
		return nil
	}
	return json.Unmarshal(raw, (*[]string)(a))
}

// verify checks an ID token as OpenID Connect asks, and returns its subject.
func (c *Client) verify(ctx context.Context, token, nonce string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("the ID token isn't a signed JWT")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	var claims struct {
		Iss   string   `json:"iss"`
		Sub   string   `json:"sub"`
		Aud   audience `json:"aud"`
		Exp   float64  `json:"exp"`
		Nbf   float64  `json:"nbf"`
		Nonce string   `json:"nonce"`
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if decode(parts[0], &header) != nil || decode(parts[1], &claims) != nil || err != nil {
		return "", errors.New("the ID token can't be read")
	}
	// Only the algorithm that the app is set to. A token could otherwise pick a
	// weaker one, or none.
	if header.Alg != "ES256" || len(signature) != 64 {
		return "", errors.New("the ID token isn't signed with ES256")
	}
	key, err := c.key(ctx, header.Kid)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		return "", errors.New("the ID token's signature is wrong")
	}

	now := float64(c.now().Unix())
	const skew = 60 // seconds that the clocks may differ
	switch {
	case claims.Iss != issuer:
		return "", errors.New("the ID token is from another issuer")
	case len(claims.Aud) != 1 || claims.Aud[0] != c.id:
		return "", errors.New("the ID token is for another app")
	case claims.Exp <= now || claims.Nbf > now+skew:
		return "", errors.New("the ID token isn't valid at this time")
	case nonce == "" || subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(nonce)) != 1:
		return "", errors.New("the ID token doesn't belong to this sign-in")
	case claims.Sub == "":
		return "", errors.New("the ID token names nobody")
	}
	return claims.Sub, nil
}

func decode(part string, out any) error {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// key fetches Anthropic's public key with an id. Sign-ins are rare, so the keys
// aren't kept: a changed key works at once.
func (c *Client) key(ctx context.Context, id string) (*ecdsa.PublicKey, error) {
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			Kid string `json:"kid"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"keys"`
	}
	if err := c.call(ctx, http.MethodGet, c.keys, nil, &set); err != nil {
		return nil, fmt.Errorf("signing keys: %w", err)
	}
	for _, k := range set.Keys {
		if id == "" || k.Kid != id || k.Kty != "EC" || k.Crv != "P-256" {
			continue
		}
		x, errX := base64.RawURLEncoding.DecodeString(k.X)
		y, errY := base64.RawURLEncoding.DecodeString(k.Y)
		if errX != nil || errY != nil || len(x) > 32 || len(y) > 32 {
			break
		}
		point := make([]byte, 65) // 4, then both numbers with zeros in front
		point[0] = 4
		copy(point[33-len(x):33], x)
		copy(point[65-len(y):], y)
		key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
		if err != nil {
			break
		}
		return key, nil
	}
	return nil, errors.New("signing keys: none fits the ID token")
}

var errorCode = regexp.MustCompile(`^[a-z_]{1,40}$`)

// call sends a request, with a JSON body if there is one, and reads the JSON
// answer into out. Its errors never hold the body of the request or of the
// answer, which can hold a secret, a code or a token.
func (c *Client) call(ctx context.Context, method, address string, body map[string]string, out any) error {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return errors.New("the request can't be made")
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, payload)
	if err != nil {
		return errors.New("the request can't be made")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New("can't be reached")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return errors.New("the answer can't be read")
	}
	if resp.StatusCode/100 != 2 {
		// OAuth explains a failure with a word such as invalid_grant.
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &failure) == nil && errorCode.MatchString(failure.Error) {
			return fmt.Errorf("status %d (%s)", resp.StatusCode, failure.Error)
		}
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	if json.Unmarshal(raw, out) != nil {
		return errors.New("the answer can't be read")
	}
	return nil
}
