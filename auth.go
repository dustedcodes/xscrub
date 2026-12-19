package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dustedcodes/xscrub/internal/out"
	"github.com/dustedcodes/xscrub/internal/purge"
	"github.com/dustedcodes/xscrub/internal/xapi"
)

// tokenPath is where "xscrub login" saves the OAuth 2.0 token.
func tokenPath() (string, error) {
	if p := os.Getenv("XSCRUB_TOKEN_FILE"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "xscrub", "x-oauth2-token.json"), nil
}

func loadToken(path string) (*xapi.Token, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the token path is the user's own config dir or XSCRUB_TOKEN_FILE.
	if err != nil {
		return nil, err
	}
	var t xapi.Token
	if err = json.Unmarshal(b, &t); err != nil || t.AccessToken == "" {
		return nil, fmt.Errorf("%s is not a valid xscrub token file; run \"xscrub login\" again", path)
	}
	return &t, nil
}

// saveToken writes the token readable only by the current user, atomically,
// so a crash never leaves a half-written file behind.
func saveToken(path string, t *xapi.Token) (err error) {
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// G117: writing the token is the point; the file is created 0600 below.
	b, err := json.MarshalIndent(t, "", "  ") //nolint:gosec // G117: persisting the user's own token to a 0600 file.
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(b)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func cmdLogin(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("login", flag.ContinueOnError)
	flags.SetOutput(stderr)
	clientID := flags.String("client-id", os.Getenv("XSCRUB_CLIENT_ID"), "OAuth 2.0 Client ID of your X app (or set XSCRUB_CLIENT_ID)")
	redirect := flags.String("redirect", xapi.DefaultRedirectURL, "callback URL; must match one registered in your X app exactly")
	noBrowser := flags.Bool("no-browser", false, "print the authorization URL instead of opening a browser")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*clientID) == "" {
		return errors.New("an OAuth 2.0 Client ID is required: pass -client-id or set XSCRUB_CLIENT_ID (see README, step 4b)")
	}
	path, err := tokenPath()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	// The secret is only needed for "Web App" (confidential) clients and is
	// read from the environment so it never lands in shell history.
	cfg := xapi.NewOAuth2Config(strings.TrimSpace(*clientID), os.Getenv("XSCRUB_CLIENT_SECRET"), *redirect)
	open := openBrowser
	if *noBrowser {
		open = nil
	}
	tok, err := xapi.Login(ctx, cfg, open, stdout)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("timed out waiting for authorization; run \"xscrub login\" again")
	case errors.Is(err, context.Canceled):
		return errors.New("login cancelled")
	case err != nil:
		return err
	}
	if err = saveToken(path, tok); err != nil {
		return fmt.Errorf("saving token: %w", err)
	}
	p := out.New(stdout)
	p.Printf("\nLogged in. Token saved to %s\n", path)
	p.Println(`api mode will now use it. Run "xscrub logout" when you're done.`)
	return p.Err()
}

func cmdLogout(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("logout", flag.ContinueOnError)
	flags.SetOutput(stderr)
	if err := flags.Parse(args); err != nil {
		return err
	}
	path, err := tokenPath()
	if err != nil {
		return err
	}
	p := out.New(stdout)
	tok, err := loadToken(path)
	if errors.Is(err, fs.ErrNotExist) {
		p.Println("Not logged in.")
		return p.Err()
	}
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg := xapi.NewOAuth2Config(tok.ClientID, os.Getenv("XSCRUB_CLIENT_SECRET"), "")
	warn := out.New(stderr)
	if tok.RefreshToken != "" {
		if rerr := cfg.Revoke(ctx, tok.RefreshToken, "refresh_token"); rerr != nil {
			warn.Printf("warning: %v\n", rerr)
		}
	}
	if rerr := cfg.Revoke(ctx, tok.AccessToken, "access_token"); rerr != nil {
		warn.Printf("warning: %v\n", rerr)
	}
	// Remove the local token even if X couldn't revoke it.
	if err = os.Remove(path); err != nil {
		return err
	}
	p.Printf("Logged out and removed %s\n", path)
	return errors.Join(p.Err(), warn.Err())
}

// newAPIClient signs in with the OAuth 2.0 token from "xscrub login" if
// there is one, and otherwise with OAuth 1.0a keys from the environment.
//
// An OAuth 2.0 token from an older "xscrub login" may lack scopes that newer
// commands need: that is reported here, before anything is changed.
func newAPIClient(pricing purge.Pricing, p *out.Writer, scopes ...string) (*xapi.Client, error) {
	prices := xapi.Prices{Delete: pricing.PerDelete, Like: pricing.PerLike, UserRead: pricing.PerUserRead}

	path, err := tokenPath()
	if err != nil {
		return nil, err
	}
	tok, err := loadToken(path)
	switch {
	case err == nil:
		if !tok.HasScopes(scopes...) {
			return nil, fmt.Errorf(`your "xscrub login" token doesn't allow this (it lacks %s); run "xscrub login" again to grant it`,
				strings.Join(scopes, ", "))
		}
		cfg := xapi.NewOAuth2Config(tok.ClientID, os.Getenv("XSCRUB_CLIENT_SECRET"), "")
		auth := xapi.NewOAuth2(cfg, tok, func(t *xapi.Token) error { return saveToken(path, t) })
		p.Printf("Signing in with OAuth 2.0 (token from %s).\n\n", path)
		return xapi.New(auth, prices), p.Err()
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}

	env, err := requireEnv("XSCRUB_API_KEY", "XSCRUB_API_SECRET", "XSCRUB_ACCESS_TOKEN", "XSCRUB_ACCESS_SECRET")
	if err != nil {
		return nil, fmt.Errorf("api mode needs credentials: run \"xscrub login\" (OAuth 2.0), or set OAuth 1.0a keys (%w)", err)
	}
	p.Print("Signing in with OAuth 1.0a keys from the environment.\n\n")
	return xapi.New(
		xapi.Credentials{ConsumerKey: env[0], ConsumerSecret: env[1], AccessToken: env[2], AccessSecret: env[3]},
		prices,
	), p.Err()
}

// openBrowser opens an https URL in the user's default browser.
func openBrowser(target string) error {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" {
		return fmt.Errorf("refusing to open %q: not an https URL", target)
	}
	var name string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		name, args = "open", []string{target}
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", target}
	default:
		name, args = "xdg-open", []string{target}
	}
	return exec.Command(name, args...).Start() //nolint:gosec,noctx // G204: fixed opener command with a validated https URL; browser process is intentionally detached from the login context.
}
