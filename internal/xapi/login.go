package xapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

const loginSuccessPage = `<!doctype html><meta charset="utf-8"><title>xscrub</title>
<body style="font-family:system-ui,sans-serif;max-width:32rem;margin:4rem auto;line-height:1.5">
<h1>xscrub is authorized</h1><p>You can close this tab and go back to your terminal.</p></body>`

// Login runs the OAuth 2.0 authorization code flow with PKCE. It starts a
// local server on the redirect URL, has open show X's consent page in the
// browser, and waits for X to redirect back with a code, which it exchanges
// for a token.
func Login(ctx context.Context, cfg OAuth2Config, open func(string) error, out io.Writer) (*Token, error) {
	ru, err := url.Parse(cfg.RedirectURL)
	if err != nil || ru.Scheme != "http" || ru.Port() == "" || !isLoopback(ru.Hostname()) {
		return nil, fmt.Errorf("redirect URL %q must look like http://127.0.0.1:8765/callback", cfg.RedirectURL)
	}

	hosts := []string{ru.Hostname()}
	if ru.Hostname() == "localhost" {
		hosts = []string{"127.0.0.1", "::1"}
	}
	var listeners []net.Listener
	var listenErr error
	for _, h := range hosts {
		ln, err := net.Listen("tcp", net.JoinHostPort(h, ru.Port()))
		if err != nil {
			listenErr = err
			continue
		}
		listeners = append(listeners, ln)
	}
	if len(listeners) == 0 {
		return nil, fmt.Errorf("can't listen on %s (is the port in use? pass a different -redirect and register it in your X app): %w", ru.Host, listenErr)
	}

	verifier := newVerifier()
	state := newVerifier()
	type result struct {
		code string
		err  error
	}
	results := make(chan result, 1)

	path := ru.Path
	if path == "" {
		path = "/"
	}
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var res result
		switch {
		case q.Get("error") != "":
			res.err = fmt.Errorf("X declined the authorization: %s %s", q.Get("error"), q.Get("error_description"))
		case q.Get("state") != state:
			res.err = errors.New("the login response didn't match this login attempt; start again")
		case q.Get("code") == "":
			res.err = errors.New("X didn't return an authorization code")
		default:
			res.code = q.Get("code")
		}
		if res.err != nil {
			http.Error(w, "xscrub: "+res.err.Error(), http.StatusBadRequest)
		} else {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, loginSuccessPage)
		}
		select {
		case results <- res:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, ln := range listeners {
		go srv.Serve(ln)
	}
	defer srv.Close()

	authURL := cfg.AuthCodeURL(state, codeChallenge(verifier))
	if open == nil {
		fmt.Fprintf(out, "Open this URL in a browser where you're logged in to X, and approve access:\n\n  %s\n\n", authURL)
	} else {
		fmt.Fprintf(out, "Opening X in your browser to authorize xscrub. If it doesn't open, visit:\n\n  %s\n\n", authURL)

		if err := open(authURL); err != nil {
			fmt.Fprintf(out, "(couldn't open a browser: %v)\n", err)
		}
	}
	fmt.Fprintln(out, "Waiting for you to approve access…")

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-results:
		if res.err != nil {
			return nil, res.err
		}
		return cfg.Exchange(ctx, res.code, verifier)
	}
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
