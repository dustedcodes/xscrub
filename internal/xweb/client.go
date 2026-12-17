// Package xweb deletes posts and undoes likes through the internal GraphQL
// API that x.com itself uses, authenticated with your logged-in browser
// session. It costs nothing, but it is not an official API: X may change it
// at any time, and automating it may break X's Terms of Service.
package xweb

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
	"time"

	"github.com/dustedcodes/xscrub/internal/httpx"
	"github.com/dustedcodes/xscrub/internal/purge"
	"github.com/dustedcodes/xscrub/internal/userlist"
)

// DefaultBaseURL is the X web app.
const DefaultBaseURL = "https://x.com"

// GraphQL operations xscrub uses.
const (
	OpDeleteTweet     = "DeleteTweet"
	OpFavoriteTweet   = "FavoriteTweet"
	OpUnfavoriteTweet = "UnfavoriteTweet"
)

// unfollowPath is the REST endpoint x.com's own Unfollow button calls. Unlike
// the GraphQL operations it has no query ID, so it only needs the bearer.
const unfollowPath = "/i/api/1.1/friendships/destroy.json"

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
}

// New returns a client for x.com.
func New(s Session, cfg Config) *Client {
	return &Client{
		HTTP:    &http.Client{Timeout: 30 * time.Second},
		BaseURL: DefaultBaseURL,
		Session: s,
		Config:  cfg,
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

// Unfollow unfollows an account, by user ID or handle. An account that no
// longer exists or is suspended returns purge.ErrGone.
func (c *Client) Unfollow(ctx context.Context, u userlist.User) error {
	form := url.Values{"skip_status": {"1"}}
	switch {
	case u.ID != "":
		form.Set("user_id", u.ID)
	case u.Handle != "":
		form.Set("screen_name", u.Handle)
	default:
		return errors.New("no user ID or handle to unfollow")
	}
	if c.Config.Bearer == "" {
		return fmt.Errorf("%w: no bearer token", purge.ErrFatal)
	}
	resp, err := c.post(ctx, unfollowPath, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	return classifyUnfollow(resp.Status, resp.Header, resp.Body)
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
	resp, err := c.post(ctx, "/i/api/graphql/"+qid+"/"+op, "application/json", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	return classify(op, resp.Status, resp.Header, resp.Body)
}

// post sends an authenticated request to an x.com API path, the way the web
// app does.
func (c *Client) post(ctx context.Context, path, contentType string, body io.Reader) (httpx.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, body)
	if err != nil {
		return httpx.Response{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Config.Bearer)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Cookie", c.Session.cookie())
	req.Header.Set("X-Csrf-Token", c.Session.CT0)
	req.Header.Set("X-Twitter-Auth-Type", "OAuth2Session")
	req.Header.Set("X-Twitter-Active-User", "yes")
	return httpx.Do(c.HTTP, req, 1<<20)
}

// classify turns an x.com GraphQL response into nil or one of the purge
// errors. It must never panic, whatever x.com sends back.
func classify(op string, status int, h http.Header, body []byte) error {
	switch {
	case status == http.StatusTooManyRequests:
		return &purge.RateLimitError{Reset: httpx.ResetTime(h, time.Now(), 15*time.Minute)}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("%w: x.com rejected the session (HTTP %d); copy fresh auth_token and ct0 cookies from your browser: %s",
			purge.ErrFatal, status, httpx.Snippet(body))
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %s endpoint not found (HTTP 404); its query ID is probably outdated", purge.ErrFatal, op)
	case status >= 300:
		return fmt.Errorf("x.com: HTTP %d: %s", status, httpx.Snippet(body))
	}

	e, ok := firstGraphQLError(body)
	if !ok {
		return nil
	}
	msg := strings.ToLower(e.Message)
	notFound := e.Code == 144 || strings.Contains(msg, "not found") || strings.Contains(msg, "no status")

	if e.Code == 88 {
		return &purge.RateLimitError{Reset: httpx.ResetTime(h, time.Now(), 15*time.Minute)}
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

// Error codes of x.com's REST API that mean the account to unfollow is gone:
// "Sorry, that page does not exist", "User not found" and "User has been
// suspended". Code 64 (your own account is suspended) is not among them.
var goneUserCodes = map[int]bool{34: true, 50: true, 63: true}

// classifyUnfollow turns a friendships/destroy response into nil or one of
// the purge errors. It must never panic, whatever x.com sends back.
func classifyUnfollow(status int, h http.Header, body []byte) error {
	e, hasErr := firstGraphQLError(body) // the REST API uses the same error shape
	switch {
	case status == http.StatusTooManyRequests || (hasErr && e.Code == 88):
		return &purge.RateLimitError{Reset: httpx.ResetTime(h, time.Now(), 15*time.Minute)}
	case hasErr && goneUserCodes[e.Code]:
		return purge.ErrGone
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("%w: x.com rejected the session (HTTP %d); copy fresh auth_token and ct0 cookies from your browser: %s",
			purge.ErrFatal, status, httpx.Snippet(body))
	case status == http.StatusNotFound:
		// Without a "user not found" code, the endpoint itself is gone.
		return fmt.Errorf("%w: x.com's unfollow endpoint was not found (HTTP 404): %s", purge.ErrFatal, httpx.Snippet(body))
	case status >= 300:
		return fmt.Errorf("x.com: HTTP %d: %s", status, httpx.Snippet(body))
	case hasErr:
		return fmt.Errorf("x.com unfollow: %s (code %d)", e.Message, e.Code)
	}
	return nil
}

type graphQLError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// firstGraphQLError returns the first entry of a GraphQL "errors" array, if
// the body has one. A 2xx body without errors means success.
func firstGraphQLError(body []byte) (graphQLError, bool) {
	var r struct {
		Errors []graphQLError `json:"errors"`
	}
	if err := json.Unmarshal(body, &r); err != nil || len(r.Errors) == 0 {
		return graphQLError{}, false
	}
	return r.Errors[0], true
}
