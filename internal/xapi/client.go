// Package xapi deletes posts and likes through the official, paid X API v2
// (pay-per-use), authenticated as your own account with OAuth 2.0 (via
// "xscrub login") or OAuth 1.0a keys.
package xapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dustedcodes/xscrub/internal/httpx"
	"github.com/dustedcodes/xscrub/internal/purge"
	"github.com/dustedcodes/xscrub/internal/userlist"
)

// DefaultBaseURL is the X API host.
const DefaultBaseURL = "https://api.x.com"

// Prices are what X charges per successful request, used to track spend.
type Prices struct {
	Delete   float64
	Like     float64
	UserRead float64
}

// Authorizer adds credentials to a request: OAuth 1.0a Credentials or an
// OAuth 2.0 token.
type Authorizer interface {
	Authorize(ctx context.Context, req *http.Request) error
}

// refresher is an Authorizer that can get new credentials after a 401.
type refresher interface {
	ForceRefresh(ctx context.Context) error
}

// Client is a minimal X API v2 client.
type Client struct {
	HTTP    *http.Client
	BaseURL string
	Auth    Authorizer
	Prices  Prices

	mu     sync.Mutex
	userID string
	spent  float64
}

// New returns a client for the public X API.
func New(auth Authorizer, prices Prices) *Client {
	return &Client{
		HTTP:    &http.Client{Timeout: 30 * time.Second},
		BaseURL: DefaultBaseURL,
		Auth:    auth,
		Prices:  prices,
	}
}

// Spent returns the estimated USD billed so far, counting successful requests.
func (c *Client) Spent() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spent
}

// UserID looks up (once) the numeric ID of the authenticated account, which
// the like endpoints need.
func (c *Client) UserID(ctx context.Context) (string, error) {
	c.mu.Lock()
	id := c.userID
	c.mu.Unlock()
	if id != "" {
		return id, nil
	}
	body, err := c.call(ctx, http.MethodGet, "/2/users/me", nil, c.Prices.UserRead)
	if err != nil {
		return "", err
	}
	var r struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err = json.Unmarshal(body, &r); err != nil || r.Data.ID == "" {
		return "", fmt.Errorf("%w: unexpected /2/users/me response: %s", purge.ErrFatal, httpx.Snippet(body))
	}
	c.mu.Lock()
	c.userID = r.Data.ID
	c.mu.Unlock()
	return r.Data.ID, nil
}

// DeletePost deletes a post, reply or repost. Reposts are removed by
// deleting the repost's own ID, which is what the archive lists.
func (c *Client) DeletePost(ctx context.Context, id string) error {
	_, err := c.call(ctx, http.MethodDelete, "/2/tweets/"+url.PathEscape(id), nil, c.Prices.Delete)
	return err
}

// Like likes a post. Liking an already liked post succeeds.
func (c *Client) Like(ctx context.Context, id string) error {
	uid, err := c.UserID(ctx)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, http.MethodPost, "/2/users/"+url.PathEscape(uid)+"/likes",
		map[string]string{"tweet_id": id}, c.Prices.Like)
	return err
}

// Unlike undoes a like. The API reports success whether or not the post was
// liked, so it never returns purge.ErrNotLiked for a stale like; it does for
// posts that no longer exist.
func (c *Client) Unlike(ctx context.Context, id string) error {
	uid, err := c.UserID(ctx)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, http.MethodDelete, "/2/users/"+url.PathEscape(uid)+"/likes/"+url.PathEscape(id), nil, c.Prices.Delete)
	if errors.Is(err, purge.ErrGone) {
		return purge.ErrNotLiked
	}
	return err
}

// Unfollow unfollows an account. A handle is first looked up to find the
// account's user ID (a paid user lookup). An account that no longer exists
// returns purge.ErrGone; unfollowing an account you don't follow succeeds.
func (c *Client) Unfollow(ctx context.Context, u userlist.User) error {
	uid, err := c.UserID(ctx)
	if err != nil {
		return err
	}
	target := u.ID
	if target == "" {
		if target, err = c.lookupHandle(ctx, u.Handle); err != nil {
			return err
		}
	}
	_, err = c.call(ctx, http.MethodDelete,
		"/2/users/"+url.PathEscape(uid)+"/following/"+url.PathEscape(target), nil, c.Prices.Delete)
	return err
}

// lookupHandle returns the user ID of a handle, or purge.ErrGone if no
// account has it (anymore).
func (c *Client) lookupHandle(ctx context.Context, handle string) (string, error) {
	body, err := c.call(ctx, http.MethodGet, "/2/users/by/username/"+url.PathEscape(handle), nil, c.Prices.UserRead)
	if err != nil {
		return "", err
	}
	var r struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err = json.Unmarshal(body, &r); err != nil || !isUserID(r.Data.ID) {
		return "", fmt.Errorf("unexpected user lookup response: %s", httpx.Snippet(body))
	}
	return r.Data.ID, nil
}

func isUserID(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (c *Client) call(ctx context.Context, method, p string, payload any, price float64) ([]byte, error) {
	var payloadBytes []byte
	if payload != nil {
		var err error
		if payloadBytes, err = json.Marshal(payload); err != nil {
			return nil, err
		}
	}

	for attempt := 0; ; attempt++ {
		var body io.Reader
		if payloadBytes != nil {
			body = bytes.NewReader(payloadBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+p, body)
		if err != nil {
			return nil, err
		}
		// A JSON body is not part of the OAuth 1.0a signature.
		if err = c.Auth.Authorize(ctx, req); err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "xscrub")
		if payloadBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := httpx.Do(c.HTTP, req, 1<<20)
		if err != nil {
			return nil, err
		}

		// An OAuth 2.0 access token can be revoked or expire early: refresh
		// it once and try again.
		if resp.Status == http.StatusUnauthorized && attempt == 0 {
			if r, ok := c.Auth.(refresher); ok {
				if err = r.ForceRefresh(ctx); err != nil {
					return nil, err
				}
				continue
			}
		}

		if resp.Status >= 200 && resp.Status < 300 {
			c.mu.Lock()
			c.spent += price
			c.mu.Unlock()
		}
		return resp.Body, classify(resp.Status, resp.Header, resp.Body)
	}
}

// Problem types that mean the credentials or app setup are wrong, so every
// request would fail.
var fatalProblems = []string{"client-forbidden", "unsupported-authentication", "oauth1-permissions", "client-not-enrolled"}

// classify turns an X API response into nil or one of the purge errors. It
// must never panic, whatever the API sends back.
func classify(status int, h http.Header, body []byte) error {
	switch {
	case status == http.StatusTooManyRequests:
		return &purge.RateLimitError{Reset: httpx.ResetTime(h, time.Now(), 15*time.Minute)}
	case status == http.StatusNotFound:
		return purge.ErrGone
	case status == http.StatusPaymentRequired:
		return fmt.Errorf("%w: the X API says payment required; top up your credits (HTTP 402): %s", purge.ErrFatal, httpx.Snippet(body))
	case status == http.StatusUnauthorized:
		return fmt.Errorf("%w: the X API rejected your credentials (HTTP 401): %s", purge.ErrFatal, httpx.Snippet(body))
	case status == http.StatusForbidden:
		for _, p := range fatalProblems {
			if bytes.Contains(body, []byte(p)) {
				return fmt.Errorf("%w: the X API refused the request (HTTP 403); check that the app has read+write user access: %s",
					purge.ErrFatal, httpx.Snippet(body))
			}
		}
		// Otherwise it's about this one post, e.g. from a protected account.
		return fmt.Errorf("the X API refused the request (HTTP 403): %s", httpx.Snippet(body))
	case status >= 300:
		return fmt.Errorf("the X API request failed (HTTP %d): %s", status, httpx.Snippet(body))
	}

	var r struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type   string `json:"type"`
			Title  string `json:"title"`
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &r) == nil && len(r.Data) == 0 && len(r.Errors) > 0 {
		e := r.Errors[0]
		if strings.Contains(e.Type, "resource-not-found") {
			return purge.ErrGone
		}
		return fmt.Errorf("the X API returned an error: %s: %s", e.Title, e.Detail)
	}
	return nil
}
