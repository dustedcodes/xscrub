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
