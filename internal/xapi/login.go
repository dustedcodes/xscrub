package xapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dustedcodes/xscrub/internal/out"
)

const loginSuccessPage = `<!doctype html><meta charset="utf-8"><title>xscrub</title>
<body style="font-family:system-ui,sans-serif;max-width:32rem;margin:4rem auto;line-height:1.5">
<h1>xscrub is authorized</h1><p>You can close this tab and go back to your terminal.</p></body>`

// Login runs the OAuth 2.0 authorization code flow with PKCE. It starts a
// local server on the redirect URL, has open show X's consent page in the
// browser (or prints the URL when open is nil), and waits for X to redirect
// back with a code, which it exchanges for a token.
func Login(ctx context.Context, cfg OAuth2Config, open func(string) error, w io.Writer) (*Token, error) {
	return login(ctx, cfg, open, w, listen)
}

func login(ctx context.Context, cfg OAuth2Config, open func(string) error, w io.Writer,
	listenFn func(context.Context, *url.URL) ([]net.Listener, error),
) (tok *Token, err error) {
	ru, err := url.Parse(cfg.RedirectURL)
	if err != nil || ru.Scheme != "http" || ru.Port() == "" || !isLoopback(ru.Hostname()) {
		return nil, fmt.Errorf("redirect URL %q must look like http://127.0.0.1:8765/callback", cfg.RedirectURL)
	}
	listeners, err := listenFn(ctx, ru)
	if err != nil {
		return nil, err
	}

	verifier := newVerifier()
	state := newVerifier()
	type result struct {
		code string
		err  error
	}
	results := make(chan result, 1)
	deliver := func(r result) {
		select {
		case results <- r:
		default: // a result is already waiting; ignore later callbacks
		}
	}

	path := ru.Path
	if path == "" {
		path = "/"
	}
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var res result
		switch {
		// Check the state first, so a request that isn't X's redirect for
		// this login attempt can't end it with an error parameter either.
		case subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1:
			res.err = errors.New("the login response didn't match this login attempt; start again")
		case q.Get("error") != "":
			res.err = fmt.Errorf("authorization was declined on X: %s %s", q.Get("error"), q.Get("error_description"))
		case q.Get("code") == "":
			res.err = errors.New("the redirect from X had no authorization code")
		default:
			res.code = q.Get("code")
		}
		if res.err != nil {
			http.Error(rw, "xscrub: "+res.err.Error(), http.StatusBadRequest)
		} else {
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
			http.ServeContent(rw, r, "", time.Time{}, strings.NewReader(loginSuccessPage))
		}
		deliver(res)
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, ln := range listeners {
		go func() {
			if serr := srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
				deliver(result{err: fmt.Errorf("login callback server: %w", serr)})
			}
		}()
	}
	defer func() {
		if cerr := srv.Close(); cerr != nil && err == nil {
			tok, err = nil, fmt.Errorf("stopping the login callback server: %w", cerr)
		}
	}()

	o := out.New(w)
	authURL := cfg.AuthCodeURL(state, codeChallenge(verifier))
	if open == nil {
		o.Printf("Open this URL in a browser where you're logged in to X, and approve access:\n\n  %s\n\n", authURL)
	} else {
		o.Printf("Opening X in your browser to authorize xscrub. If it doesn't open, visit:\n\n  %s\n\n", authURL)
		if oerr := open(authURL); oerr != nil {
			o.Printf("(couldn't open a browser: %v)\n", oerr)
		}
	}
	o.Println("Waiting for you to approve access…")
	if err = o.Err(); err != nil {
		return nil, fmt.Errorf("printing the authorization URL: %w", err)
	}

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

// listen opens the loopback listeners for the redirect URL. For "localhost"
// it listens on both IPv4 and IPv6, since browsers may resolve either.
func listen(ctx context.Context, ru *url.URL) ([]net.Listener, error) {
	hosts := []string{ru.Hostname()}
	if ru.Hostname() == "localhost" {
		hosts = []string{"127.0.0.1", "::1"}
	}
	var lc net.ListenConfig
	var listeners []net.Listener
	var listenErr error
	for _, h := range hosts {
		ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(h, ru.Port()))
		if err != nil {
			listenErr = err
			continue
		}
		listeners = append(listeners, ln)
	}
	if len(listeners) == 0 {
		return nil, fmt.Errorf("can't listen on %s (is the port in use? pass a different -redirect and register it in your X app): %w",
			ru.Host, listenErr)
	}
	return listeners, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
