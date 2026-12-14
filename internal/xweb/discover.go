package xweb

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/dustedcodes/xscrub/internal/httpx"
)

// Config is what the web client needs besides your session: the public
// bearer token that x.com's own JavaScript sends, and the current query ID of
// each GraphQL operation. X changes both from time to time, so they are read
// from x.com's JavaScript bundle at startup rather than hard-coded.
type Config struct {
	Bearer   string
	QueryIDs map[string]string
}

// Missing lists what is still unknown for the given operations.
func (c Config) Missing(ops ...string) []string {
	var m []string
	if c.Bearer == "" {
		m = append(m, "bearer token")
	}
	for _, op := range ops {
		if c.QueryIDs[op] == "" {
			m = append(m, op+" query ID")
		}
	}
	return m
}

var knownOps = map[string]bool{OpDeleteTweet: true, OpFavoriteTweet: true, OpUnfavoriteTweet: true}

var (
	mainScript = regexp.MustCompile(`["'](https?://[^"']+/responsive-web/client-web(?:-legacy)?/main\.[0-9A-Za-z]+\.js)["']`)
	bearer     = regexp.MustCompile(`"(AAAAAAAAAAAAAAAAAAAAA[A-Za-z0-9%]{30,})"`)
	queryID    = regexp.MustCompile(`queryId:"([A-Za-z0-9_-]+)",operationName:"([A-Za-z]+)"`)
)

// ParseBundle extracts the bearer token and query IDs from x.com's main
// JavaScript bundle.
func ParseBundle(js string) Config {
	cfg := Config{QueryIDs: map[string]string{}}
	if m := bearer.FindStringSubmatch(js); m != nil {
		cfg.Bearer = m[1]
	}
	for _, m := range queryID.FindAllStringSubmatch(js, -1) {
		if knownOps[m[2]] {
			cfg.QueryIDs[m[2]] = m[1]
		}
	}
	return cfg
}

// Discover loads x.com, finds its main JavaScript bundle and reads the
// bearer token and the query IDs of ops from it.
func Discover(ctx context.Context, httpc *http.Client, baseURL string, s Session, ops ...string) (Config, error) {
	html, err := get(ctx, httpc, baseURL+"/", s)
	if err != nil {
		return Config{}, err
	}
	m := mainScript.FindStringSubmatch(html)
	if m == nil {
		return Config{}, fmt.Errorf("could not find x.com's main script in %s", baseURL)
	}
	if err = checkScriptHost(baseURL, m[1]); err != nil {
		return Config{}, err
	}
	// The bundle is public: never send the session cookies with it.
	js, err := get(ctx, httpc, m[1], Session{})
	if err != nil {
		return Config{}, err
	}
	cfg := ParseBundle(js)
	if missing := cfg.Missing(ops...); len(missing) > 0 {
		return cfg, fmt.Errorf("could not find %s in %s", strings.Join(missing, ", "), m[1])
	}
	return cfg, nil
}

func get(ctx context.Context, httpc *http.Client, target string, s Session) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	if s.AuthToken != "" {
		req.Header.Set("Cookie", s.cookie())
	}
	resp, err := httpx.Do(httpc, req, httpx.MaxBody)
	if err != nil {
		return "", err
	}
	if resp.Status != http.StatusOK {
		return "", fmt.Errorf("GET %s: HTTP %d", target, resp.Status)
	}
	return string(resp.Body), nil
}

// checkScriptHost only allows the main bundle to come from x.com itself or
// X's CDN, so a tampered page can't point discovery somewhere else.
func checkScriptHost(baseURL, script string) error {
	base, err := url.Parse(baseURL)
	if err != nil {
		return err
	}
	u, err := url.Parse(script)
	if err != nil {
		return fmt.Errorf("main script URL: %w", err)
	}
	if u.Host != base.Host && u.Host != "abs.twimg.com" {
		return fmt.Errorf("main script is served from unexpected host %q", u.Host)
	}
	return nil
}
