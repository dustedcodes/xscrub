package xweb

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dustedcodes/xscrub/internal/purge"
	"github.com/dustedcodes/xscrub/internal/userlist"
)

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

const fakeBearer = "AAAAAAAAAAAAAAAAAAAAAfakefakefakefakefakefakefakefake%3Dfake"

const fakeBundle = `e.exports={queryId:"del123",operationName:"DeleteTweet",operationType:"mutation"};
e.exports={queryId:"fav789",operationName:"FavoriteTweet",operationType:"mutation"};
e.exports={queryId:"unfav456",operationName:"UnfavoriteTweet",operationType:"mutation"};
e.exports={queryId:"other",operationName:"CreateTweet",operationType:"mutation"};
const t="` + fakeBearer + `";`

func TestDiscover(t *testing.T) {
	const baseURL = "https://x.test.invalid"
	httpc := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Header.Get("Cookie") != "auth_token=a; ct0=c" {
				t.Errorf("home page fetched without session cookie")
			}
			w.Write([]byte(`<script src="https://abs.twimg.com/responsive-web/client-web/main.abc123.js"></script>`))
		case "/responsive-web/client-web/main.abc123.js":
			// Security invariant: session cookies must never be sent to the script bundle.
			if got := r.Header.Get("Cookie"); got != "" {
				t.Errorf("script bundle request leaked Cookie header %q", got)
			}
			w.Write([]byte(fakeBundle))
		default:
			http.NotFound(w, r)
		}
	})

	cfg, err := Discover(t.Context(), httpc, baseURL, Session{"a", "c"},
		OpDeleteTweet, OpFavoriteTweet, OpUnfavoriteTweet)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{OpDeleteTweet: "del123", OpFavoriteTweet: "fav789", OpUnfavoriteTweet: "unfav456"}
	if cfg.Bearer != fakeBearer || len(cfg.QueryIDs) != len(want) {
		t.Fatalf("cfg = %+v", cfg)
	}
	for op, id := range want {
		if cfg.QueryIDs[op] != id {
			t.Errorf("%s = %q, want %q", op, cfg.QueryIDs[op], id)
		}
	}

	if _, err := Discover(t.Context(), httpc, baseURL, Session{"a", "c"}, "Missing"); err == nil {
		t.Error("expected error for an operation that isn't in the bundle")
	}
}

func TestClient(t *testing.T) {
	httpc := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Csrf-Token") != "c" || r.Header.Get("Authorization") != "Bearer "+fakeBearer {
			t.Errorf("missing auth headers on %s", r.URL.Path)
		}
		var body struct {
			Variables map[string]any `json:"variables"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		id := body.Variables["tweet_id"]

		switch {
		case id == "limited":
			w.WriteHeader(http.StatusTooManyRequests)
		case id == "expired":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/i/api/graphql/del123/DeleteTweet" && id == "1":
			w.Write([]byte(`{"data":{"delete_tweet":{"tweet_results":{}}}}`))
		case r.URL.Path == "/i/api/graphql/del123/DeleteTweet" && id == "2":
			w.Write([]byte(`{"errors":[{"code":144,"message":"No status found with that ID."}]}`))
		case r.URL.Path == "/i/api/graphql/fav789/FavoriteTweet" && id == "3":
			w.Write([]byte(`{"data":{"favorite_tweet":"Done"}}`))
		case r.URL.Path == "/i/api/graphql/fav789/FavoriteTweet" && id == "4":
			w.Write([]byte(`{"errors":[{"code":139,"message":"Authorization: Actor has already favorited tweet."}]}`))
		case r.URL.Path == "/i/api/graphql/fav789/FavoriteTweet" && id == "5":
			w.Write([]byte(`{"errors":[{"code":144,"message":"Not found"}]}`))
		case r.URL.Path == "/i/api/graphql/unfav456/UnfavoriteTweet" && id == "3":
			w.Write([]byte(`{"data":{"unfavorite_tweet":"Done"}}`))
		case r.URL.Path == "/i/api/graphql/unfav456/UnfavoriteTweet" && id == "6":
			w.Write([]byte(`{"errors":[{"code":144,"message":"Not found"}]}`))
		default:
			http.NotFound(w, r)
		}
	})

	c := New(Session{"a", "c"}, ParseBundle(fakeBundle))
	c.BaseURL = "https://x.test.invalid"
	c.HTTP = httpc
	ctx := t.Context()

	check := func(name string, err, want error) {
		t.Helper()
		if want == nil && err != nil || want != nil && !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", name, err, want)
		}
	}
	check("delete 1", c.DeletePost(ctx, "1"), nil)
	check("delete 2", c.DeletePost(ctx, "2"), purge.ErrGone)
	check("like 3", c.Like(ctx, "3"), nil)
	check("like 4", c.Like(ctx, "4"), purge.ErrAlreadyLiked)
	check("like 5", c.Like(ctx, "5"), purge.ErrGone)
	check("unlike 3", c.Unlike(ctx, "3"), nil)
	check("unlike 6", c.Unlike(ctx, "6"), purge.ErrNotLiked)
	check("expired", c.DeletePost(ctx, "expired"), purge.ErrFatal)
	check("outdated query ID", c.DeletePost(ctx, "unknown"), purge.ErrFatal)

	var rl *purge.RateLimitError
	if err := c.Unlike(ctx, "limited"); !errors.As(err, &rl) {
		t.Errorf("limited: err = %v, want rate limit", err)
	}
}

func TestDiscoverRejectsForeignScriptHost(t *testing.T) {
	httpc := newHandlerClient(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`<script src="https://evil.example/responsive-web/client-web/main.abc.js"></script>`))
	})
	if _, err := Discover(t.Context(), httpc, "https://x.test.invalid", Session{"a", "c"}, OpDeleteTweet); err == nil {
		t.Fatal("expected error for a bundle on another host")
	}
}

func FuzzParseBundle(f *testing.F) {
	f.Add(fakeBundle)
	f.Add(`queryId:"",operationName:"DeleteTweet"`)
	f.Add(`"AAAAAAAAAAAAAAAAAAAAA"`)
	f.Fuzz(func(t *testing.T, js string) {
		cfg := ParseBundle(js)
		for op, id := range cfg.QueryIDs {
			if !knownOps[op] || id == "" {
				t.Fatalf("unexpected query ID %q for %q", id, op)
			}
		}
	})
}

func FuzzClassify(f *testing.F) {
	ops := []string{OpDeleteTweet, OpFavoriteTweet, OpUnfavoriteTweet}
	f.Add(uint8(0), 200, []byte(`{"data":{}}`))
	f.Add(uint8(1), 200, []byte(`{"errors":[{"code":139,"message":"already favorited"}]}`))
	f.Add(uint8(2), 200, []byte(`{"errors":[{"code":144}]}`))
	f.Add(uint8(0), 429, []byte(``))
	f.Add(uint8(1), 403, []byte(`<html>`))
	f.Fuzz(func(t *testing.T, opIdx uint8, status int, body []byte) {
		op := ops[int(opIdx)%len(ops)]
		err := classify(op, status, http.Header{}, body)
		if status >= 300 && err == nil {
			t.Fatalf("HTTP %d classified as success", status)
		}
		if errors.Is(err, purge.ErrAlreadyLiked) && op != OpFavoriteTweet {
			t.Fatalf("%s returned ErrAlreadyLiked", op)
		}
		if errors.Is(err, purge.ErrNotLiked) && op != OpUnfavoriteTweet {
			t.Fatalf("%s returned ErrNotLiked", op)
		}
	})
}

func TestUnfollow(t *testing.T) {
	httpc := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/i/api/1.1/friendships/destroy.json" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Csrf-Token") != "c" || r.Header.Get("Authorization") != "Bearer "+fakeBearer ||
			r.Header.Get("Cookie") != "auth_token=a; ct0=c" {
			t.Errorf("missing auth headers")
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.PostForm.Get("user_id") != "" && r.PostForm.Get("screen_name") != "" {
			t.Errorf("sent both user_id and screen_name")
		}
		switch r.PostForm.Get("user_id") + r.PostForm.Get("screen_name") {
		case "12", "jack":
			w.Write([]byte(`{"id_str":"12","screen_name":"jack","following":false}`))
		case "nobody":
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"errors":[{"code":50,"message":"User not found."}]}`))
		case "suspended":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"errors":[{"code":63,"message":"User has been suspended."}]}`))
		case "limited":
			w.WriteHeader(http.StatusTooManyRequests)
		case "expired":
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"errors":[{"code":32,"message":"Could not authenticate you."}]}`))
		case "locked":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"errors":[{"code":64,"message":"Your account is suspended."}]}`))
		case "broken":
			w.WriteHeader(http.StatusInternalServerError)
		}
	})

	// No GraphQL query IDs are needed, only the bearer.
	c := New(Session{"a", "c"}, Config{Bearer: fakeBearer})
	c.BaseURL = "https://x.test.invalid"
	c.HTTP = httpc
	ctx := t.Context()

	check := func(u userlist.User, want error) {
		t.Helper()
		err := c.Unfollow(ctx, u)
		if want == nil && err != nil || want != nil && !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", u, err, want)
		}
	}
	check(userlist.User{ID: "12"}, nil)
	check(userlist.User{Handle: "jack"}, nil)
	check(userlist.User{Handle: "nobody"}, purge.ErrGone)
	check(userlist.User{Handle: "suspended"}, purge.ErrGone)
	check(userlist.User{Handle: "expired"}, purge.ErrFatal)
	check(userlist.User{Handle: "locked"}, purge.ErrFatal)

	var rl *purge.RateLimitError
	if err := c.Unfollow(ctx, userlist.User{Handle: "limited"}); !errors.As(err, &rl) {
		t.Errorf("limited: err = %v, want rate limit", err)
	}
	if err := c.Unfollow(ctx, userlist.User{Handle: "broken"}); err == nil || errors.Is(err, purge.ErrFatal) {
		t.Errorf("broken: err = %v, want a non-fatal error", err)
	}
	if err := c.Unfollow(ctx, userlist.User{}); err == nil {
		t.Error("empty user: expected error")
	}

	// A 404 without a "user not found" code means the endpoint is gone: stop,
	// rather than record every account as already unfollowed.
	c.BaseURL = "https://x.test.invalid/moved"
	check(userlist.User{Handle: "jack"}, purge.ErrFatal)

	c.Config.Bearer = ""
	check(userlist.User{Handle: "jack"}, purge.ErrFatal)
}

func FuzzClassifyUnfollow(f *testing.F) {
	f.Add(200, []byte(`{"id_str":"1"}`))
	f.Add(404, []byte(`{"errors":[{"code":50,"message":"User not found."}]}`))
	f.Add(403, []byte(`{"errors":[{"code":63}]}`))
	f.Add(200, []byte(`{"errors":[{"code":88}]}`))
	f.Add(404, []byte(`<html>`))
	f.Fuzz(func(t *testing.T, status int, body []byte) {
		err := classifyUnfollow(status, http.Header{}, body)
		if status >= 300 && err == nil {
			t.Fatalf("HTTP %d classified as success", status)
		}
		if errors.Is(err, purge.ErrGone) {
			if e, ok := firstGraphQLError(body); !ok || !goneUserCodes[e.Code] {
				t.Fatalf("ErrGone without a user-gone error code: %q", body)
			}
		}
	})
}

func TestDiscoverErrorsAndSameHost(t *testing.T) {
	const baseURL = "https://x.test.invalid"

	// Same-host legacy bundle still must not receive session cookies.
	sameHost := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Write([]byte(`<script src="https://x.test.invalid/responsive-web/client-web-legacy/main.z9.js"></script>`))
		case "/responsive-web/client-web-legacy/main.z9.js":
			if got := r.Header.Get("Cookie"); got != "" {
				t.Errorf("same-host bundle leaked Cookie %q", got)
			}
			w.Write([]byte(fakeBundle))
		}
	})
	if cfg, err := Discover(t.Context(), sameHost, baseURL, Session{"a", "c"}, OpDeleteTweet); err != nil || cfg.Bearer != fakeBearer {
		t.Errorf("same-host legacy discover: cfg=%+v, err=%v", cfg, err)
	}

	// Non-200 home page, missing script tag, and missing bearer fail cleanly.
	for name, h := range map[string]http.HandlerFunc{
		"home 500":      func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"no script tag": func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`<html></html>`)) },
		"bundle 404": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				w.Write([]byte(`<script src="https://abs.twimg.com/responsive-web/client-web/main.1.js"></script>`))
				return
			}
			http.NotFound(w, r)
		},
		"missing bearer": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				w.Write([]byte(`<script src="https://abs.twimg.com/responsive-web/client-web/main.1.js"></script>`))
				return
			}
			w.Write([]byte(`e.exports={queryId:"del123",operationName:"DeleteTweet"}`))
		},
	} {
		if _, err := Discover(t.Context(), newHandlerClient(h), baseURL, Session{"a", "c"}, OpDeleteTweet); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestClientMissingQueryIDAndClassifyEdgeCases(t *testing.T) {
	c := New(Session{"a", "c"}, Config{Bearer: fakeBearer, QueryIDs: map[string]string{}})
	if err := c.DeletePost(t.Context(), "1"); !errors.Is(err, purge.ErrFatal) {
		t.Errorf("missing query ID: err = %v, want fatal", err)
	}

	var rl *purge.RateLimitError
	if err := classify(OpDeleteTweet, http.StatusOK, http.Header{}, []byte(`{"errors":[{"code":88,"message":"Rate limit"}]}`)); !errors.As(err, &rl) {
		t.Errorf("code 88: err = %v, want rate limit", err)
	}
	if err := classify(OpDeleteTweet, http.StatusInternalServerError, http.Header{}, []byte("err")); err == nil || errors.Is(err, purge.ErrFatal) {
		t.Errorf("500: err = %v, want non-fatal", err)
	}
	if err := classify(OpDeleteTweet, http.StatusOK, http.Header{}, []byte(`{"errors":[{"code":999,"message":"weird"}]}`)); err == nil || errors.Is(err, purge.ErrFatal) {
		t.Errorf("unknown code: err = %v, want non-fatal", err)
	}
	if err := classifyUnfollow(http.StatusOK, http.Header{}, []byte(`{"errors":[{"code":34,"message":"not found"}]}`)); !errors.Is(err, purge.ErrGone) {
		t.Errorf("unfollow code 34: err = %v, want ErrGone", err)
	}
	if err := classifyUnfollow(http.StatusOK, http.Header{}, []byte(`{"errors":[{"code":88,"message":"limit"}]}`)); !errors.As(err, &rl) {
		t.Errorf("unfollow code 88: err = %v, want rate limit", err)
	}
	if err := classifyUnfollow(http.StatusOK, http.Header{}, []byte(`{"errors":[{"code":999,"message":"weird"}]}`)); err == nil || errors.Is(err, purge.ErrFatal) {
		t.Errorf("unfollow unknown code: err = %v, want non-fatal", err)
	}
}
