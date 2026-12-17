package xapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dustedcodes/xscrub/internal/httpx"
	"github.com/dustedcodes/xscrub/internal/purge"
)

// X's OAuth 2.0 endpoints, and the redirect URL xscrub listens on during login.
const (
	DefaultAuthURL     = "https://x.com/i/oauth2/authorize"
	DefaultTokenURL    = "https://api.x.com/2/oauth2/token" //nolint:gosec // G101: an endpoint URL, not a credential.
	DefaultRevokeURL   = "https://api.x.com/2/oauth2/revoke"
	DefaultRedirectURL = "http://127.0.0.1:8765/callback"
)

// Scopes are the permissions xscrub asks for: deleting posts needs
// tweet.read, tweet.write and users.read; liking and unliking need
// like.write; unfollowing needs follows.write; offline.access returns a
// refresh token, so a purge that runs for hours outlives the 2-hour access
// token.
var Scopes = []string{"tweet.read", "tweet.write", "users.read", "like.write", "follows.write", "offline.access"}

// Token is a saved OAuth 2.0 user token.
type Token struct {
	ClientID     string    `json:"client_id"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry"`
	Scope        string    `json:"scope,omitempty"`
}

// HasScopes reports whether the token was granted all of scopes. A token
// whose scopes X didn't report is assumed to have them, and requests fail
// with an HTTP 403 if it doesn't.
func (t *Token) HasScopes(scopes ...string) bool {
	if t == nil {
		return false
	}
	if t.Scope == "" {
		return true
	}
	granted := strings.Fields(t.Scope)
	for _, s := range scopes {
		if !slices.Contains(granted, s) {
			return false
		}
	}
	return true
}

// OAuth2Config describes the X app that xscrub signs in through.
type OAuth2Config struct {
	ClientID     string
	ClientSecret string // only for confidential ("Web App") clients; empty for "Native App"
	RedirectURL  string
	AuthURL      string
	TokenURL     string
	RevokeURL    string
	HTTP         *http.Client
}

// NewOAuth2Config returns a config for X's production endpoints.
func NewOAuth2Config(clientID, clientSecret, redirectURL string) OAuth2Config {
	if redirectURL == "" {
		redirectURL = DefaultRedirectURL
	}
	return OAuth2Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
		AuthURL:      DefaultAuthURL,
		TokenURL:     DefaultTokenURL,
		RevokeURL:    DefaultRevokeURL,
		HTTP:         &http.Client{Timeout: 30 * time.Second},
	}
}

// AuthCodeURL is the X consent page the user opens in their browser.
func (c OAuth2Config) AuthCodeURL(state, codeChallenge string) string {
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {c.ClientID},
		"redirect_uri":          {c.RedirectURL},
		"scope":                 {strings.Join(Scopes, " ")},
		"state":                 {state},
		"code_challenge":        {codeChallenge},
		"code_challenge_method": {"S256"},
	}
	return c.AuthURL + "?" + q.Encode()
}

// Exchange trades an authorization code for a token.
func (c OAuth2Config) Exchange(ctx context.Context, code, verifier string) (*Token, error) {
	return c.tokenRequest(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.RedirectURL},
		"code_verifier": {verifier},
	})
}

// Refresh trades a refresh token for a new token. X rotates refresh tokens:
// the old one stops working, so the new token must be saved straight away.
func (c OAuth2Config) Refresh(ctx context.Context, refreshToken string) (*Token, error) {
	return c.tokenRequest(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

// Revoke invalidates an access or refresh token.
func (c OAuth2Config) Revoke(ctx context.Context, token, hint string) error {
	status, body, err := c.post(ctx, c.RevokeURL, url.Values{"token": {token}, "token_type_hint": {hint}})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("revoking %s: HTTP %d: %s", hint, status, httpx.Snippet(body))
	}
	return nil
}

func (c OAuth2Config) tokenRequest(ctx context.Context, form url.Values) (*Token, error) {
	status, body, err := c.post(ctx, c.TokenURL, form)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		err := fmt.Errorf("the X token request failed (HTTP %d): %s", status, httpx.Snippet(body))
		if status == http.StatusBadRequest || status == http.StatusUnauthorized {
			// invalid_grant, invalid_client: retrying won't help.
			return nil, fmt.Errorf("%w: %w", purge.ErrFatal, err)
		}
		return nil, err
	}
	var r struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(body, &r); err != nil || r.AccessToken == "" {
		return nil, fmt.Errorf("unexpected token response: %s", httpx.Snippet(body))
	}
	t := &Token{ClientID: c.ClientID, AccessToken: r.AccessToken, RefreshToken: r.RefreshToken, Scope: r.Scope}
	if r.ExpiresIn > 0 {
		t.Expiry = time.Now().Add(time.Duration(r.ExpiresIn) * time.Second)
	}
	return t, nil
}

func (c OAuth2Config) post(ctx context.Context, endpoint string, form url.Values) (int, []byte, error) {
	form.Set("client_id", c.ClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "xscrub")
	if c.ClientSecret != "" {
		req.SetBasicAuth(c.ClientID, c.ClientSecret)
	}
	httpc := c.HTTP
	if httpc == nil {
		httpc = http.DefaultClient
	}
	resp, err := httpx.Do(httpc, req, 1<<20)
	return resp.Status, resp.Body, err
}

// OAuth2 authorizes API requests with a user access token and refreshes it
// shortly before it expires, or when X rejects it.
type OAuth2 struct {
	Config OAuth2Config
	// Save persists a refreshed token. It must succeed, because X has
	// already invalidated the previous refresh token.
	Save func(*Token) error

	mu  sync.Mutex
	tok *Token
}

// NewOAuth2 returns an Authorizer for a saved token.
func NewOAuth2(cfg OAuth2Config, tok *Token, save func(*Token) error) *OAuth2 {
	return &OAuth2{Config: cfg, Save: save, tok: tok}
}

// Authorize sets the bearer token, refreshing it first if it is about to expire.
func (a *OAuth2) Authorize(ctx context.Context, req *http.Request) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.tok.Expiry.IsZero() && time.Now().After(a.tok.Expiry.Add(-time.Minute)) {
		if err := a.refreshLocked(ctx); err != nil {
			return err
		}
	}
	req.Header.Set("Authorization", "Bearer "+a.tok.AccessToken)
	return nil
}

// ForceRefresh gets a new access token, after X rejected the current one.
func (a *OAuth2) ForceRefresh(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refreshLocked(ctx)
}

func (a *OAuth2) refreshLocked(ctx context.Context) error {
	if a.tok.RefreshToken == "" {
		return fmt.Errorf(`%w: the X access token expired and there is no refresh token; run "xscrub login" again`, purge.ErrFatal)
	}
	t, err := a.Config.Refresh(ctx, a.tok.RefreshToken)
	if err != nil {
		return fmt.Errorf(`refreshing the X access token (run "xscrub login" again if this persists): %w`, err)
	}
	if t.RefreshToken == "" {
		t.RefreshToken = a.tok.RefreshToken
	}
	a.tok = t
	if a.Save != nil {
		if err := a.Save(t); err != nil {
			return fmt.Errorf("%w: saving the refreshed X token: %w", purge.ErrFatal, err)
		}
	}
	return nil
}

// newVerifier returns a PKCE code verifier (43 URL-safe characters).
func newVerifier() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// codeChallenge is the S256 PKCE challenge for a verifier (RFC 7636).
func codeChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
