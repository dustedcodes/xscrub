package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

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
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var t xapi.Token
	if err := json.Unmarshal(b, &t); err != nil || t.AccessToken == "" {
		return nil, fmt.Errorf("%s is not a valid xscrub token file; run \"xscrub login\" again", path)
	}
	return &t, nil
}

// saveToken writes the token readable only by the current user, atomically,
// so a crash never leaves a half-written file behind.
func saveToken(path string, t *xapi.Token) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".token-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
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
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return errors.New("timed out waiting for authorization; run \"xscrub login\" again")
		case errors.Is(err, context.Canceled):
			return errors.New("login cancelled")
		}
		return err
	}
	if err := saveToken(path, tok); err != nil {
		return fmt.Errorf("saving token: %w", err)
	}
	fmt.Fprintf(stdout, "\nLogged in. Token saved to %s\n", path)
	fmt.Fprintln(stdout, `api mode will now use it. Run "xscrub logout" when you're done.`)
	return nil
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
	tok, err := loadToken(path)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(stdout, "Not logged in.")
		return nil
	}
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg := xapi.NewOAuth2Config(tok.ClientID, os.Getenv("XSCRUB_CLIENT_SECRET"), "")
	if tok.RefreshToken != "" {
		if err := cfg.Revoke(ctx, tok.RefreshToken, "refresh_token"); err != nil {
			fmt.Fprintf(stderr, "warning: %v\n", err)
		}
	}
	if err := cfg.Revoke(ctx, tok.AccessToken, "access_token"); err != nil {
		fmt.Fprintf(stderr, "warning: %v\n", err)
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Logged out and removed %s\n", path)
	return nil
}

// newAPIClient signs in with the OAuth 2.0 token from "xscrub login" if
// there is one, and otherwise with OAuth 1.0a keys from the environment.
func newAPIClient(p purge.Pricing, stdout io.Writer) (*xapi.Client, error) {
	prices := xapi.Prices{Delete: p.PerDelete, Like: p.PerLike, UserRead: p.PerUserRead}

	path, err := tokenPath()
	if err != nil {
		return nil, err
	}
	tok, err := loadToken(path)
	switch {
	case err == nil:
		cfg := xapi.NewOAuth2Config(tok.ClientID, os.Getenv("XSCRUB_CLIENT_SECRET"), "")
		auth := xapi.NewOAuth2(cfg, tok, func(t *xapi.Token) error { return saveToken(path, t) })
		fmt.Fprintf(stdout, "Signing in with OAuth 2.0 (token from %s).\n\n", path)
		return xapi.New(auth, prices), nil
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}

	env, err := requireEnv("XSCRUB_API_KEY", "XSCRUB_API_SECRET", "XSCRUB_ACCESS_TOKEN", "XSCRUB_ACCESS_SECRET")
	if err != nil {
		return nil, fmt.Errorf("api mode needs credentials: run \"xscrub login\" (OAuth 2.0), or set OAuth 1.0a keys (%w)", err)
	}
	fmt.Fprint(stdout, "Signing in with OAuth 1.0a keys from the environment.\n\n")
	return xapi.New(
		xapi.Credentials{ConsumerKey: env[0], ConsumerSecret: env[1], AccessToken: env[2], AccessSecret: env[3]},
		prices,
	), nil
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}
