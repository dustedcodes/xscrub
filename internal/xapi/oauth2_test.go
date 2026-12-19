package xapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dustedcodes/xscrub/internal/purge"
)

// RFC 7636, appendix B.
func TestCodeChallenge(t *testing.T) {
	got := codeChallenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk")
	if want := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"; got != want {
		t.Errorf("challenge = %s, want %s", got, want)
	}
	if v := newVerifier(); len(v) < 43 || len(v) > 128 {
		t.Errorf("verifier length %d outside PKCE's 43..128", len(v))
	}
}

// memListener is an in-memory net.Listener backed by net.Pipe so OAuth login
// tests exercise the real http.Server without opening TCP sockets.
type memListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
	addr   net.Addr
}

type dummyAddr string

func (dummyAddr) Network() string  { return "tcp" }
func (a dummyAddr) String() string { return string(a) }

func newMemListener() *memListener {
	return &memListener{
		conns:  make(chan net.Conn),
		closed: make(chan struct{}),
		addr:   dummyAddr("127.0.0.1:8765"),
	}
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *memListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *memListener) Addr() net.Addr { return l.addr }

func (l *memListener) dialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		client.Close()
		server.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	}
}

func (l *memListener) client() *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: l.dialContext}}
}

func memListenFn(ln *memListener) func(context.Context, *url.URL) ([]net.Listener, error) {
	return func(context.Context, *url.URL) ([]net.Listener, error) {
		return []net.Listener{ln}, nil
	}
}

func getCallback(ctx context.Context, c *http.Client, target string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	b, rerr := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(b), rerr
}

// fakeX is an OAuth 2.0 token endpoint that issues a1, a2, … and r1, r2, ….
type fakeX struct {
	mu        sync.Mutex
	challenge string // from the consent URL, to check the verifier
	issued    int
	forms     []url.Values
	fail      bool
}

func (f *fakeX) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		r.ParseForm()
		f.forms = append(f.forms, r.PostForm)
		if f.fail {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":"invalid_request","error_description":"Value passed for the token was invalid."}`)
			return
		}
		if r.PostForm.Get("client_id") != "cid" {
			t.Errorf("token request without client_id: %v", r.PostForm)
		}
		if r.PostForm.Get("grant_type") == "authorization_code" {
			if r.PostForm.Get("code") != "the-code" || codeChallenge(r.PostForm.Get("code_verifier")) != f.challenge {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
		}
		f.issued++
		fmt.Fprintf(w, `{"token_type":"bearer","expires_in":7200,"access_token":"a%d","refresh_token":"r%d","scope":"tweet.read"}`, f.issued, f.issued)
	}
}

func TestLogin(t *testing.T) {
	fx := &fakeX{}
	ln := newMemListener()
	cfg := NewOAuth2Config("cid", "", "http://127.0.0.1:8765/callback")
	cfg.TokenURL = "https://api.test.invalid/2/oauth2/token"
	cfg.HTTP = newHandlerClient(fx.handler(t))

	// Play the browser: check the consent URL, then follow X's redirect back.
	var page string
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	open := func(authURL string) error {
		u, _ := url.Parse(authURL)
		q := u.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "cid" ||
			!strings.Contains(q.Get("scope"), "like.write") || !strings.Contains(q.Get("scope"), "offline.access") {
			t.Errorf("unexpected consent URL: %s", authURL)
		}
		fx.challenge = q.Get("code_challenge")
		status, body, err := getCallback(ctx, ln.client(), q.Get("redirect_uri")+"?code=the-code&state="+url.QueryEscape(q.Get("state")))
		if err != nil {
			cancel()
			return err
		}
		if status != http.StatusOK {
			t.Errorf("callback status = %d, want 200", status)
		}
		page = body
		return nil
	}

	tok, err := login(ctx, cfg, open, io.Discard, memListenFn(ln))
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "a1" || tok.RefreshToken != "r1" || tok.ClientID != "cid" || tok.Expiry.IsZero() {
		t.Errorf("token = %+v", tok)
	}
	if !strings.Contains(page, "authorized") {
		t.Errorf("browser page = %q", page)
	}
}

func TestLoginRejectsForeignState(t *testing.T) {
	ln := newMemListener()
	cfg := NewOAuth2Config("cid", "", "http://127.0.0.1:8765/callback")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	open := func(authURL string) error {
		u, _ := url.Parse(authURL)
		status, _, err := getCallback(ctx, ln.client(), u.Query().Get("redirect_uri")+"?code=x&state=not-ours")
		if err != nil {
			cancel()
			return err
		}
		if status != http.StatusBadRequest {
			t.Errorf("foreign state status = %d, want 400", status)
		}
		return nil
	}
	if _, err := login(ctx, cfg, open, io.Discard, memListenFn(ln)); err == nil {
		t.Fatal("expected error for a mismatched state")
	}
}

func TestLoginRejectsNonLoopbackRedirect(t *testing.T) {
	cfg := NewOAuth2Config("cid", "", "https://example.com/callback")
	if _, err := Login(t.Context(), cfg, nil, io.Discard); err == nil {
		t.Fatal("expected error for a non-loopback redirect")
	}
}

func TestOAuth2RefreshesExpiredAndRejectedTokens(t *testing.T) {
	fx := &fakeX{issued: 0}
	cfg := NewOAuth2Config("cid", "", "")
	cfg.TokenURL = "https://api.test.invalid/2/oauth2/token"
	cfg.HTTP = newHandlerClient(fx.handler(t))
	var saved []*Token
	auth := NewOAuth2(cfg,
		&Token{ClientID: "cid", AccessToken: "old", RefreshToken: "r0", Expiry: time.Now().Add(-time.Hour)},
		func(t *Token) error { saved = append(saved, t); return nil })

	// The API accepts only a2: a1 (from the first refresh) has been revoked.
	c := New(auth, Prices{Delete: 0.01})
	c.BaseURL = "https://api.test.invalid"
	c.HTTP = newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer a2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, `{"data":{"deleted":true}}`)
	})
	if err := c.DeletePost(t.Context(), "1"); err != nil {
		t.Fatal(err)
	}

	if len(saved) != 2 || saved[1].AccessToken != "a2" || saved[1].RefreshToken != "r2" {
		t.Errorf("saved tokens = %+v, want refresh to a1 then a2", saved)
	}
	if got := fx.forms[1].Get("refresh_token"); got != "r1" {
		t.Errorf("second refresh used %q, want the rotated r1", got)
	}
	if c.Spent() != 0.01 {
		t.Errorf("spent = %v; the rejected 401 must not be counted", c.Spent())
	}
}

func TestOAuth2RefreshFailureIsFatal(t *testing.T) {
	fx := &fakeX{fail: true}
	cfg := NewOAuth2Config("cid", "", "")
	cfg.TokenURL = "https://api.test.invalid/2/oauth2/token"
	cfg.HTTP = newHandlerClient(fx.handler(t))
	auth := NewOAuth2(cfg, &Token{AccessToken: "old", RefreshToken: "r0", Expiry: time.Now().Add(-time.Hour)}, nil)

	err := auth.Authorize(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if !errors.Is(err, purge.ErrFatal) {
		t.Errorf("err = %v, want fatal (run xscrub login again)", err)
	}
}

func TestConfidentialClientUsesBasicAuth(t *testing.T) {
	cfg := NewOAuth2Config("cid", "shh", "")
	cfg.TokenURL = "https://api.test.invalid/2/oauth2/token"
	cfg.HTTP = newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		if id, secret, ok := r.BasicAuth(); !ok || id != "cid" || secret != "shh" {
			t.Errorf("missing basic auth for confidential client")
		}
		io.WriteString(w, `{"access_token":"a","expires_in":60}`)
	})
	if _, err := cfg.Refresh(t.Context(), "r"); err != nil {
		t.Fatal(err)
	}
}

func TestTokenHasScopes(t *testing.T) {
	tok := &Token{Scope: "tweet.read users.read follows.write"}
	if !tok.HasScopes("follows.write", "users.read") || !tok.HasScopes() {
		t.Error("granted scopes reported missing")
	}
	if tok.HasScopes("follows.write", "like.write") {
		t.Error("missing like.write reported granted")
	}
	if !(&Token{}).HasScopes("follows.write") {
		t.Error("a token without reported scopes should be assumed to have them")
	}
	var none *Token
	if none.HasScopes() {
		t.Error("nil token must not report scopes")
	}
	if !slices.Contains(Scopes, "follows.write") {
		t.Error("login must ask for follows.write")
	}
}

func TestOAuth2Revoke(t *testing.T) {
	cfg := NewOAuth2Config("cid", "", "")
	cfg.RevokeURL = "https://api.test.invalid/2/oauth2/revoke"
	cfg.HTTP = newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("token") == "bad" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	if err := cfg.Revoke(t.Context(), "good", "access_token"); err != nil {
		t.Errorf("Revoke good: %v", err)
	}
	if err := cfg.Revoke(t.Context(), "bad", "access_token"); err == nil {
		t.Error("Revoke bad: expected error")
	}
}

func TestOAuth2RefreshEdgeCasesAndConcurrency(t *testing.T) {
	cfg := NewOAuth2Config("cid", "", "")
	cfg.TokenURL = "https://api.test.invalid/2/oauth2/token"

	// Missing refresh token is fatal.
	noRefresh := NewOAuth2(cfg, &Token{AccessToken: "old", Expiry: time.Now().Add(-time.Hour)}, nil)
	if err := noRefresh.ForceRefresh(t.Context()); !errors.Is(err, purge.ErrFatal) {
		t.Errorf("missing refresh token: err = %v, want fatal", err)
	}

	// Failing Save callback is fatal because X has already rotated the token.
	fx := &fakeX{}
	cfg.HTTP = newHandlerClient(fx.handler(t))
	saveFail := NewOAuth2(cfg, &Token{AccessToken: "old", RefreshToken: "r0", Expiry: time.Now().Add(-time.Hour)},
		func(*Token) error { return errors.New("disk full") })
	if err := saveFail.ForceRefresh(t.Context()); !errors.Is(err, purge.ErrFatal) {
		t.Errorf("save failure: err = %v, want fatal", err)
	}

	// Concurrent Authorize calls serialize refresh safely under -race.
	fx2 := &fakeX{}
	cfg.HTTP = newHandlerClient(fx2.handler(t))
	auth := NewOAuth2(cfg, &Token{AccessToken: "old", RefreshToken: "r0", Expiry: time.Now().Add(-time.Hour)}, nil)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			if err := auth.Authorize(t.Context(), req); err != nil {
				t.Errorf("Authorize: %v", err)
			}
			if got := req.Header.Get("Authorization"); got != "Bearer a1" {
				t.Errorf("Authorization = %q, want Bearer a1", got)
			}
		})
	}
	wg.Wait()
	if fx2.issued != 1 {
		t.Errorf("concurrent expired Authorize refreshed %d times, want 1", fx2.issued)
	}
}

func TestLoginEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query string
		want  string
	}{
		{"declined", "error=access_denied&error_description=nope&state=", "declined"},
		{"missing code", "state=", "no authorization code"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln := newMemListener()
			cfg := NewOAuth2Config("cid", "", "http://127.0.0.1:8765/callback")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			open := func(authURL string) error {
				u, _ := url.Parse(authURL)
				q := u.Query()
				target := q.Get("redirect_uri") + "?" + tc.query + url.QueryEscape(q.Get("state"))
				if _, _, err := getCallback(ctx, ln.client(), target); err != nil {
					cancel()
					return err
				}
				return nil
			}
			_, err := login(ctx, cfg, open, io.Discard, memListenFn(ln))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want substring %q", err, tc.want)
			}
		})
	}

	// Context cancellation stops login cleanly when open is nil (-no-browser).
	ln := newMemListener()
	cfg := NewOAuth2Config("cid", "", "http://127.0.0.1:8765/callback")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := login(ctx, cfg, nil, io.Discard, memListenFn(ln)); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled login: err = %v, want context.Canceled", err)
	}

	// Loopback validation.
	for host, want := range map[string]bool{
		"localhost": true, "127.0.0.1": true, "::1": true, "example.com": false, "10.0.0.1": false, "": false,
	} {
		if got := isLoopback(host); got != want {
			t.Errorf("isLoopback(%q) = %v, want %v", host, got, want)
		}
	}

	// listen binds an ephemeral loopback port and can be closed cleanly.
	u, _ := url.Parse("http://127.0.0.1:0/callback")
	lns, err := listen(t.Context(), u)
	if err != nil {
		t.Fatalf("listen(127.0.0.1:0): %v", err)
	}
	for _, l := range lns {
		l.Close()
	}
}
