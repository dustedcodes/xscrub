package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dustedcodes/xscrub/internal/out"
	"github.com/dustedcodes/xscrub/internal/purge"
	"github.com/dustedcodes/xscrub/internal/xapi"
)

func TestTokenRoundTripIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "token.json")
	want := &xapi.Token{ClientID: "cid", AccessToken: "a", RefreshToken: "r", Expiry: time.Unix(2000000000, 0).UTC()}
	if err := saveToken(path, want); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("token file mode = %o, want 600", perm)
	}
	got, err := loadToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if *got != *want {
		t.Errorf("loaded %+v, want %+v", got, want)
	}
}

func TestAPIClientPrefersOAuth2Token(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token.json")
	t.Setenv("XSCRUB_TOKEN_FILE", path)
	for _, k := range []string{"XSCRUB_API_KEY", "XSCRUB_API_SECRET", "XSCRUB_ACCESS_TOKEN", "XSCRUB_ACCESS_SECRET"} {
		t.Setenv(k, "")
	}

	var buf bytes.Buffer
	if _, err := newAPIClient(purge.DefaultPricing, out.New(&buf)); err == nil || !strings.Contains(err.Error(), "xscrub login") {
		t.Errorf("without credentials: err = %v, want a hint to run xscrub login", err)
	}

	if err := saveToken(path, &xapi.Token{ClientID: "cid", AccessToken: "a"}); err != nil {
		t.Fatal(err)
	}
	c, err := newAPIClient(purge.DefaultPricing, out.New(&buf))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Auth.(*xapi.OAuth2); !ok || !strings.Contains(buf.String(), "OAuth 2.0") {
		t.Errorf("auth = %T, output %q; want OAuth 2.0", c.Auth, buf.String())
	}
}

func TestLogoutWhenNotLoggedIn(t *testing.T) {
	t.Setenv("XSCRUB_TOKEN_FILE", filepath.Join(t.TempDir(), "none.json"))
	out, err := runCmd(t, "logout")
	if err != nil || !strings.Contains(out, "Not logged in") {
		t.Errorf("out = %q, err = %v", out, err)
	}
}

func TestLoginRequiresClientID(t *testing.T) {
	t.Setenv("XSCRUB_CLIENT_ID", "")
	if _, err := runCmd(t, "login"); err == nil || !strings.Contains(err.Error(), "Client ID") {
		t.Errorf("err = %v, want missing Client ID", err)
	}
}

func TestOpenBrowserRejectsNonHTTPS(t *testing.T) {
	for _, target := range []string{
		"",
		"http://x.com/i/oauth2/authorize",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"://malformed",
		"-a",
	} {
		if err := openBrowser(target); err == nil {
			t.Errorf("openBrowser(%q): expected error for non-https URL", target)
		}
	}
}

func TestAPIClientOAuth1FallbackAndCorruptToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token.json")
	t.Setenv("XSCRUB_TOKEN_FILE", path)
	t.Setenv("XSCRUB_API_KEY", "ck")
	t.Setenv("XSCRUB_API_SECRET", "cs")
	t.Setenv("XSCRUB_ACCESS_TOKEN", "at")
	t.Setenv("XSCRUB_ACCESS_SECRET", "as")

	var buf bytes.Buffer
	c, err := newAPIClient(purge.DefaultPricing, out.New(&buf))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Auth.(xapi.Credentials); !ok || !strings.Contains(buf.String(), "OAuth 1.0a") {
		t.Errorf("auth = %T, output %q; want OAuth 1.0a", c.Auth, buf.String())
	}

	// Corrupt token file must return an error instead of silently falling back to OAuth 1.0a.
	if err := os.WriteFile(path, []byte(`{"access_token":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newAPIClient(purge.DefaultPricing, out.New(&buf)); err == nil || !strings.Contains(err.Error(), "not a valid xscrub token file") {
		t.Errorf("corrupt token: err = %v, want invalid token file error", err)
	}
}

func TestLogoutCorruptToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XSCRUB_TOKEN_FILE", path)
	if _, err := runCmd(t, "logout"); err == nil {
		t.Error("expected error for corrupt token file")
	}
}
