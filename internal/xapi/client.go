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

	"github.com/dustedcodes/xscrub/internal/purge"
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
	Now     func() time.Time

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
		Now:     time.Now,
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
	if err := json.Unmarshal(body, &r); err != nil || r.Data.ID == "" {
		return "", fmt.Errorf("%w: unexpected /2/users/me response: %s", purge.ErrFatal, purge.Snippet(body))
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
		if err := c.Auth.Authorize(ctx, req); err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "xscrub")
		if payloadBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, err
		}
		respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}

		// An OAuth 2.0 access token can be revoked or expire early: refresh
		// it once and try again.
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			if r, ok := c.Auth.(refresher); ok {
				if err := r.ForceRefresh(ctx); err != nil {
					return nil, err
				}
				continue
			}
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			c.mu.Lock()
			c.spent += price
			c.mu.Unlock()
		}
		return respBody, c.check(resp.StatusCode, resp.Header, respBody)
	}
}

// Problem types that mean the credentials or app setup are wrong, so every
// request would fail.
var fatalProblems = []string{"client-forbidden", "unsupported-authentication", "oauth1-permissions", "client-not-enrolled"}

func (c *Client) check(status int, h http.Header, body []byte) error {
	switch {
	case status == http.StatusTooManyRequests:
		return &purge.RateLimitError{Reset: purge.ResetFromHeader(h, c.Now(), 15*time.Minute)}
	case status == http.StatusNotFound:
		return purge.ErrGone
	case status == http.StatusPaymentRequired:
		return fmt.Errorf("%w: X API says payment required; top up your credits (HTTP 402): %s", purge.ErrFatal, purge.Snippet(body))
	case status == http.StatusUnauthorized:
		return fmt.Errorf("%w: X API rejected your credentials (HTTP 401): %s", purge.ErrFatal, purge.Snippet(body))
	case status == http.StatusForbidden:
		for _, p := range fatalProblems {
			if bytes.Contains(body, []byte(p)) {
				return fmt.Errorf("%w: X API refused the request (HTTP 403); check that the app has read+write user access: %s",
					purge.ErrFatal, purge.Snippet(body))
			}
		}
		// Otherwise it's about this one post, e.g. from a protected account.
		return fmt.Errorf("X API: HTTP 403: %s", purge.Snippet(body))
	case status >= 300:
		return fmt.Errorf("X API: HTTP %d: %s", status, purge.Snippet(body))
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
		return fmt.Errorf("X API: %s: %s", e.Title, e.Detail)
	}
	return nil
}
