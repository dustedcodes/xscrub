package xweb

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dustedcodes/xscrub/internal/purge"
)

const fakeBearer = "AAAAAAAAAAAAAAAAAAAAAfakefakefakefakefakefakefakefake%3Dfake"

const fakeBundle = `e.exports={queryId:"del123",operationName:"DeleteTweet",operationType:"mutation"};
e.exports={queryId:"fav789",operationName:"FavoriteTweet",operationType:"mutation"};
e.exports={queryId:"unfav456",operationName:"UnfavoriteTweet",operationType:"mutation"};
e.exports={queryId:"other",operationName:"CreateTweet",operationType:"mutation"};
const t="` + fakeBearer + `";`

func TestDiscover(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Header.Get("Cookie") != "auth_token=a; ct0=c" {
				t.Errorf("home page fetched without session cookie")
			}
			w.Write([]byte(`<script src="` + srv.URL + `/responsive-web/client-web/main.abc123.js"></script>`))
		case "/responsive-web/client-web/main.abc123.js":
			w.Write([]byte(fakeBundle))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg, err := Discover(context.Background(), srv.Client(), srv.URL, Session{"a", "c"},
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

	if _, err := Discover(context.Background(), srv.Client(), srv.URL, Session{"a", "c"}, "Missing"); err == nil {
		t.Error("expected error for an operation that isn't in the bundle")
	}
}

func TestClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}))
	defer srv.Close()

	c := New(Session{"a", "c"}, ParseBundle(fakeBundle))
	c.BaseURL = srv.URL
	ctx := context.Background()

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
