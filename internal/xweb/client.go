// Package xweb deletes posts and undoes likes through the internal GraphQL
// API that x.com itself uses, authenticated with your logged-in browser
// session. It costs nothing, but it is not an official API: X may change it
// at any time, and automating it may break X's Terms of Service.
package xweb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/dustedcodes/xscrub/internal/purge"
)

// DefaultBaseURL is the X web app.
const DefaultBaseURL = "https://x.com"

// GraphQL operations xscrub uses.
const (
	OpDeleteTweet     = "DeleteTweet"
	OpFavoriteTweet   = "FavoriteTweet"
	OpUnfavoriteTweet = "UnfavoriteTweet"
)

// Session holds the two cookies of a logged-in x.com browser session.
type Session struct {
	AuthToken string // the auth_token cookie
	CT0       string // the ct0 cookie, also sent as the CSRF token
}

func (s Session) cookie() string { return "auth_token=" + s.AuthToken + "; ct0=" + s.CT0 }

// Client calls x.com's internal GraphQL endpoints.
type Client struct {
	HTTP    *http.Client
	BaseURL string
	Session Session
	Config  Config
	Now     func() time.Time
}

// New returns a client for x.com.
func New(s Session, cfg Config) *Client {
	return &Client{
		HTTP:    &http.Client{Timeout: 30 * time.Second},
		BaseURL: DefaultBaseURL,
		Session: s,
		Config:  cfg,
		Now:     time.Now,
	}
}

// DeletePost deletes a post, reply or repost.
func (c *Client) DeletePost(ctx context.Context, id string) error {
	return c.mutate(ctx, OpDeleteTweet, map[string]any{"tweet_id": id, "dark_request": false})
}

// Like likes a post.
func (c *Client) Like(ctx context.Context, id string) error {
	return c.mutate(ctx, OpFavoriteTweet, map[string]any{"tweet_id": id})
}

// Unlike undoes a like.
func (c *Client) Unlike(ctx context.Context, id string) error {
	return c.mutate(ctx, OpUnfavoriteTweet, map[string]any{"tweet_id": id})
}

func (c *Client) mutate(ctx context.Context, op string, vars map[string]any) error {
	qid := c.Config.QueryIDs[op]
	if qid == "" {
		return fmt.Errorf("%w: no query ID for %s", purge.ErrFatal, op)
	}
	payload, err := json.Marshal(map[string]any{"variables": vars, "queryId": qid})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.BaseURL+"/i/api/graphql/"+qid+"/"+op, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Config.Bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", c.Session.cookie())
	req.Header.Set("X-Csrf-Token", c.Session.CT0)
	req.Header.Set("X-Twitter-Auth-Type", "OAuth2Session")
	req.Header.Set("X-Twitter-Active-User", "yes")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	return c.check(op, resp.StatusCode, resp.Header, body)
}

func (c *Client) check(op string, status int, h http.Header, body []byte) error {
	switch {
	case status == http.StatusTooManyRequests:
		return &purge.RateLimitError{Reset: purge.ResetFromHeader(h, c.Now(), 15*time.Minute)}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("%w: x.com rejected the session (HTTP %d); copy fresh auth_token and ct0 cookies from your browser: %s",
			purge.ErrFatal, status, purge.Snippet(body))
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %s endpoint not found (HTTP 404); its query ID is probably outdated", purge.ErrFatal, op)
	case status >= 300:
		return fmt.Errorf("x.com: HTTP %d: %s", status, purge.Snippet(body))
	}

	var r struct {
		Errors []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &r) != nil || len(r.Errors) == 0 {
		return nil
	}
	e := r.Errors[0]
	msg := strings.ToLower(e.Message)
	notFound := e.Code == 144 || strings.Contains(msg, "not found") || strings.Contains(msg, "no status")

	if e.Code == 88 {
		return &purge.RateLimitError{Reset: purge.ResetFromHeader(h, c.Now(), 15*time.Minute)}
	}
	switch op {
	case OpDeleteTweet:
		if notFound {
			return purge.ErrGone
		}
	case OpFavoriteTweet:
		if e.Code == 139 || strings.Contains(msg, "already favorited") || strings.Contains(msg, "already liked") {
			return purge.ErrAlreadyLiked
		}
		if notFound {
			return purge.ErrGone
		}
	case OpUnfavoriteTweet:
		// Either the post is gone or X has no live like for it (a stale like).
		// Re-liking tells the two apart.
		if notFound || strings.Contains(msg, "already") || strings.Contains(msg, "not favorited") || strings.Contains(msg, "not liked") {
			return purge.ErrNotLiked
		}
	}
	return fmt.Errorf("x.com %s: %s (code %d)", op, e.Message, e.Code)
}
