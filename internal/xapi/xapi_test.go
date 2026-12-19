package xapi

import (
	"context"
	"crypto/fips140"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dustedcodes/xscrub/internal/purge"
	"github.com/dustedcodes/xscrub/internal/userlist"
)

// The worked example from X's "Creating a signature" documentation.
func TestSignatureMatchesXDocs(t *testing.T) {
	u, _ := url.Parse("https://api.twitter.com/1.1/statuses/update.json")
	params := url.Values{
		"status":                 {"Hello Ladies + Gentlemen, a signed OAuth request!"},
		"include_entities":       {"true"},
		"oauth_consumer_key":     {"xvz1evFS4wEEPTGEFPHBog"},
		"oauth_nonce":            {"kYjzVBB8Y0ZFabxSWbWovY3uYSQ2pTgmZeNu2VS4cg"},
		"oauth_signature_method": {"HMAC-SHA1"},
		"oauth_timestamp":        {"1318622958"},
		"oauth_token":            {"370773112-GmHxMAgYyLbNEtIKZeRNFsMKPR9EyMZeS9weJAEb"},
		"oauth_version":          {"1.0"},
	}
	got, err := sign(signatureBase("POST", u, params),
		"kAcSOqF21Fu85e7zjz7ZN2U4ZRhfV3WpwPAoE3Z7kBw",
		"LswwdoUaIvS8ltyTt5jkRh4J50vUPVVHtR2YPi5kE")
	if fips140.Enforced() {
		if !errors.Is(err, errOAuth1FIPS) {
			t.Fatalf("in FIPS 140-only mode: err = %v, want errOAuth1FIPS", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if want := "hCtSmYh+iHYCEqBWrE7C7hYmtUk="; got != want {
		t.Errorf("signature = %s, want %s", got, want)
	}
}

func TestOAuth1Authorize(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "https://api.x.com/2/tweets/1?x=y", nil)
	err := Credentials{"ck", "cs", "at", "as"}.Authorize(t.Context(), req)
	if fips140.Enforced() {
		if !errors.Is(err, purge.ErrFatal) || !errors.Is(err, errOAuth1FIPS) {
			t.Fatalf("in FIPS 140-only mode: err = %v, want fatal errOAuth1FIPS", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	h := req.Header.Get("Authorization")
	for _, want := range []string{"OAuth ", `oauth_consumer_key="ck"`, `oauth_token="at"`, `oauth_signature_method="HMAC-SHA1"`, "oauth_signature="} {
		if !strings.Contains(h, want) {
			t.Errorf("Authorization header %q missing %q", h, want)
		}
	}
}

// bearer is a test Authorizer, so client tests don't depend on OAuth 1.0a
// (and its HMAC-SHA1, which FIPS 140-only mode forbids).
type bearer string

func (b bearer) Authorize(_ context.Context, req *http.Request) error {
	req.Header.Set("Authorization", "Bearer "+string(b))
	return nil
}

// handlerTransport invokes an http.Handler in memory so tests never open TCP
// sockets and pass identically in network-isolated sandboxes.
type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	req := r.Clone(r.Context())
	if req.Body == nil {
		req.Body = http.NoBody
	}
	req.RequestURI = req.URL.RequestURI()
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

func newHandlerClient(h http.HandlerFunc) *http.Client {
	return &http.Client{Transport: handlerTransport{h: h}}
}

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	c := New(bearer("test"), Prices{Delete: 0.01, Like: 0.015, UserRead: 0.01})
	c.BaseURL = "https://api.test.invalid"
	c.HTTP = newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Errorf("missing Authorization header on %s", r.URL.Path)
		}
		h(w, r)
	})
	return c
}

func TestDeletePost(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/2/tweets/1":
			w.Write([]byte(`{"data":{"deleted":true}}`))
		case "/2/tweets/2":
			w.WriteHeader(http.StatusNotFound)
		case "/2/tweets/3":
			w.Write([]byte(`{"errors":[{"type":"https://api.x.com/2/problems/resource-not-found","title":"Not Found Error"}]}`))
		case "/2/tweets/4":
			w.Header().Set("X-Rate-Limit-Reset", "2000000000")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/2/tweets/5":
			w.WriteHeader(http.StatusPaymentRequired)
		case "/2/tweets/6":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"type":"https://api.x.com/2/problems/client-forbidden","reason":"client-not-enrolled"}`))
		case "/2/tweets/7":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"detail":"You are not allowed to delete this Tweet."}`))
		}
	})
	ctx := t.Context()

	if err := c.DeletePost(ctx, "1"); err != nil {
		t.Errorf("delete 1: %v", err)
	}
	for _, id := range []string{"2", "3"} {
		if err := c.DeletePost(ctx, id); !errors.Is(err, purge.ErrGone) {
			t.Errorf("delete %s: err = %v, want ErrGone", id, err)
		}
	}
	var rl *purge.RateLimitError
	if err := c.DeletePost(ctx, "4"); !errors.As(err, &rl) || !rl.Reset.Equal(time.Unix(2000000000, 0)) {
		t.Errorf("delete 4: err = %v, want rate limit until 2000000000", err)
	}
	for _, id := range []string{"5", "6"} {
		if err := c.DeletePost(ctx, id); !errors.Is(err, purge.ErrFatal) {
			t.Errorf("delete %s: err = %v, want fatal", id, err)
		}
	}
	if err := c.DeletePost(ctx, "7"); err == nil || errors.Is(err, purge.ErrFatal) {
		t.Errorf("delete 7: err = %v, want a non-fatal error for one post", err)
	}
}

func TestLikeAndUnlike(t *testing.T) {
	var calls []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/2/users/me":
			w.Write([]byte(`{"data":{"id":"42","username":"me"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/2/users/42/likes":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["tweet_id"] == "gone" {
				w.Write([]byte(`{"errors":[{"type":"https://api.x.com/2/problems/resource-not-found"}]}`))
				return
			}
			w.Write([]byte(`{"data":{"liked":true}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/2/users/42/likes/5":
			w.Write([]byte(`{"data":{"liked":false}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/2/users/42/likes/gone":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := t.Context()

	if err := c.Like(ctx, "5"); err != nil {
		t.Errorf("like 5: %v", err)
	}
	if err := c.Unlike(ctx, "5"); err != nil {
		t.Errorf("unlike 5: %v", err)
	}
	if err := c.Like(ctx, "gone"); !errors.Is(err, purge.ErrGone) {
		t.Errorf("like gone: err = %v, want ErrGone", err)
	}
	if err := c.Unlike(ctx, "gone"); !errors.Is(err, purge.ErrNotLiked) {
		t.Errorf("unlike gone: err = %v, want ErrNotLiked", err)
	}

	meCalls := 0
	for _, call := range calls {
		if call == "GET /2/users/me" {
			meCalls++
		}
	}
	if meCalls != 1 {
		t.Errorf("user lookup called %d times, want 1 (it is billed)", meCalls)
	}
	// 1 user read + 2 likes (both 2xx) + 1 unlike; the 404 isn't counted.
	if want := 0.01 + 2*0.015 + 0.01; math.Abs(c.Spent()-want) > 1e-9 {
		t.Errorf("spent = %v, want %v", c.Spent(), want)
	}
}

func TestUnfollow(t *testing.T) {
	var calls []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/2/users/me":
			w.Write([]byte(`{"data":{"id":"42"}}`))
		case r.URL.Path == "/2/users/by/username/jack":
			w.Write([]byte(`{"data":{"id":"12","username":"jack"}}`))
		case r.URL.Path == "/2/users/by/username/nobody":
			w.Write([]byte(`{"errors":[{"type":"https://api.x.com/2/problems/resource-not-found","title":"Not Found Error"}]}`))
		case r.URL.Path == "/2/users/by/username/weird":
			w.Write([]byte(`{"data":{"id":"../42/likes"}}`))
		case r.Method == http.MethodDelete && (r.URL.Path == "/2/users/42/following/12" || r.URL.Path == "/2/users/42/following/7"):
			w.Write([]byte(`{"data":{"following":false}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/2/users/42/following/404":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	})
	ctx := t.Context()

	if err := c.Unfollow(ctx, userlist.User{Handle: "jack"}); err != nil {
		t.Errorf("unfollow @jack: %v", err)
	}
	if err := c.Unfollow(ctx, userlist.User{ID: "7"}); err != nil {
		t.Errorf("unfollow 7: %v", err)
	}
	for _, u := range []userlist.User{{Handle: "nobody"}, {ID: "404"}} {
		if err := c.Unfollow(ctx, u); !errors.Is(err, purge.ErrGone) {
			t.Errorf("unfollow %s: err = %v, want ErrGone", u, err)
		}
	}
	if err := c.Unfollow(ctx, userlist.User{Handle: "weird"}); err == nil || errors.Is(err, purge.ErrFatal) {
		t.Errorf("unfollow @weird: err = %v, want a non-fatal error for a malformed lookup", err)
	}

	// An ID needs no lookup; a handle needs exactly one.
	want := []string{
		"GET /2/users/me", "GET /2/users/by/username/jack", "DELETE /2/users/42/following/12",
		"DELETE /2/users/42/following/7",
		"GET /2/users/by/username/nobody", "DELETE /2/users/42/following/404",
		"GET /2/users/by/username/weird",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %q\nwant    %q", calls, want)
	}
	// Billed: me + 3 lookups (all HTTP 200, even the one reporting an
	// error) + 2 unfollows; the 404 isn't counted.
	if want := 0.01 + 3*0.01 + 2*0.01; math.Abs(c.Spent()-want) > 1e-9 {
		t.Errorf("spent = %v, want %v", c.Spent(), want)
	}
}

func FuzzClassify(f *testing.F) {
	f.Add(200, []byte(`{"data":{"deleted":true}}`))
	f.Add(200, []byte(`{"errors":[{"type":"https://api.x.com/2/problems/resource-not-found"}]}`))
	f.Add(403, []byte(`{"type":"https://api.x.com/2/problems/client-forbidden"}`))
	f.Add(429, []byte(``))
	f.Add(500, []byte(`<html>`))
	f.Fuzz(func(t *testing.T, status int, body []byte) {
		err := classify(status, http.Header{}, body)
		if status >= 300 && err == nil {
			t.Fatalf("HTTP %d classified as success", status)
		}
	})
}

func TestClientConcurrentUserIDAndSpent(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/2/users/me":
			w.Write([]byte(`{"data":{"id":"42"}}`))
		default:
			w.Write([]byte(`{"data":{"deleted":true}}`))
		}
	})

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			if _, err := c.UserID(t.Context()); err != nil {
				t.Errorf("UserID: %v", err)
			}
			if err := c.DeletePost(t.Context(), "1"); err != nil {
				t.Errorf("DeletePost(%d): %v", i, err)
			}
			_ = c.Spent()
		})
	}
	wg.Wait()
	if c.Spent() < 16*0.01 {
		t.Errorf("spent = %v, want at least %v", c.Spent(), 16*0.01)
	}
}

func TestClientUnexpectedResponses(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/2/users/me":
			w.Write([]byte(`{"data":{}}`))
		case "/2/tweets/unauth":
			w.WriteHeader(http.StatusUnauthorized)
		case "/2/tweets/servererr":
			w.WriteHeader(http.StatusInternalServerError)
		case "/2/tweets/apierr":
			w.Write([]byte(`{"errors":[{"type":"other","title":"Bad","detail":"nope"}]}`))
		}
	})
	if _, err := c.UserID(t.Context()); !errors.Is(err, purge.ErrFatal) {
		t.Errorf("empty /2/users/me: err = %v, want fatal", err)
	}
	if err := c.DeletePost(t.Context(), "unauth"); !errors.Is(err, purge.ErrFatal) {
		t.Errorf("401: err = %v, want fatal", err)
	}
	if err := c.DeletePost(t.Context(), "servererr"); err == nil || errors.Is(err, purge.ErrFatal) {
		t.Errorf("500: err = %v, want non-fatal error", err)
	}
	if err := c.DeletePost(t.Context(), "apierr"); err == nil || errors.Is(err, purge.ErrFatal) {
		t.Errorf("api error: err = %v, want non-fatal error", err)
	}
}
