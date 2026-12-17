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

func freeRedirectURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return "http://" + addr + "/callback"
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
	tokenSrv := httptest.NewServer(fx.handler(t))
	defer tokenSrv.Close()

	cfg := NewOAuth2Config("cid", "", freeRedirectURL(t))
	cfg.TokenURL = tokenSrv.URL

	// Play the browser: check the consent URL, then follow X's redirect back.
	var page string
	open := func(authURL string) error {
		u, _ := url.Parse(authURL)
		q := u.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "cid" ||
			!strings.Contains(q.Get("scope"), "like.write") || !strings.Contains(q.Get("scope"), "offline.access") {
			t.Errorf("unexpected consent URL: %s", authURL)
		}
		fx.challenge = q.Get("code_challenge")
		resp, err := http.Get(q.Get("redirect_uri") + "?code=the-code&state=" + url.QueryEscape(q.Get("state")))
		if err != nil {
			return err
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		page = string(b)
		return nil
	}

	tok, err := Login(context.Background(), cfg, open, io.Discard)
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
	cfg := NewOAuth2Config("cid", "", freeRedirectURL(t))
	open := func(authURL string) error {
		u, _ := url.Parse(authURL)
		resp, err := http.Get(u.Query().Get("redirect_uri") + "?code=x&state=not-ours")
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if _, err := Login(context.Background(), cfg, open, io.Discard); err == nil {
		t.Fatal("expected error for a mismatched state")
	}
}

func TestLoginRejectsNonLoopbackRedirect(t *testing.T) {
	cfg := NewOAuth2Config("cid", "", "https://example.com/callback")
	if _, err := Login(context.Background(), cfg, nil, io.Discard); err == nil {
		t.Fatal("expected error for a non-loopback redirect")
	}
}

func TestOAuth2RefreshesExpiredAndRejectedTokens(t *testing.T) {
	fx := &fakeX{issued: 0}
	tokenSrv := httptest.NewServer(fx.handler(t))
	defer tokenSrv.Close()

	// The API accepts only a2: a1 (from the first refresh) has been revoked.
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer a2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, `{"data":{"deleted":true}}`)
	}))
	defer api.Close()

	cfg := NewOAuth2Config("cid", "", "")
	cfg.TokenURL = tokenSrv.URL
	var saved []*Token
	auth := NewOAuth2(cfg,
		&Token{ClientID: "cid", AccessToken: "old", RefreshToken: "r0", Expiry: time.Now().Add(-time.Hour)},
		func(t *Token) error { saved = append(saved, t); return nil })

	c := New(auth, Prices{Delete: 0.01})
	c.BaseURL = api.URL
	if err := c.DeletePost(context.Background(), "1"); err != nil {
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
	tokenSrv := httptest.NewServer(fx.handler(t))
	defer tokenSrv.Close()

	cfg := NewOAuth2Config("cid", "", "")
	cfg.TokenURL = tokenSrv.URL
	auth := NewOAuth2(cfg, &Token{AccessToken: "old", RefreshToken: "r0", Expiry: time.Now().Add(-time.Hour)}, nil)

	err := auth.Authorize(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil))
	if !errors.Is(err, purge.ErrFatal) {
		t.Errorf("err = %v, want fatal (run xscrub login again)", err)
	}
}

func TestConfidentialClientUsesBasicAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, secret, ok := r.BasicAuth(); !ok || id != "cid" || secret != "shh" {
			t.Errorf("missing basic auth for confidential client")
		}
		io.WriteString(w, `{"access_token":"a","expires_in":60}`)
	}))
	defer srv.Close()
	cfg := NewOAuth2Config("cid", "shh", "")
	cfg.TokenURL = srv.URL
	if _, err := cfg.Refresh(context.Background(), "r"); err != nil {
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
