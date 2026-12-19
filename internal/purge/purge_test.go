package purge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dustedcodes/xscrub/internal/archive"
	"github.com/dustedcodes/xscrub/internal/userlist"
)

func TestEstimatePostsAPI(t *testing.T) {
	e := EstimatePostsAPI(1000, DefaultPricing)
	if e.Requests != 1000 || math.Abs(e.CostUSD-10) > 1e-9 {
		t.Errorf("got %d requests, $%.2f; want 1000 requests, $10.00", e.Requests, e.CostUSD)
	}
	// 1000 deletes at 50 per window: the first 50 run at once, then 19 waits.
	if want := 19 * 15 * time.Minute; e.Duration != want {
		t.Errorf("duration = %s, want %s", e.Duration, want)
	}
}

func TestEstimateLikesAPI(t *testing.T) {
	auto := EstimateLikesAPI(100, RelikeAuto, DefaultPricing)
	if auto.Requests != 101 || math.Abs(auto.CostUSD-1.01) > 1e-9 {
		t.Errorf("auto: got %d requests, $%.4f; want 101, $1.01", auto.Requests, auto.CostUSD)
	}
	always := EstimateLikesAPI(100, RelikeAlways, DefaultPricing)
	// 100 unlikes at $0.01 + 100 likes at $0.015 + 1 user lookup.
	if always.Requests != 201 || math.Abs(always.CostUSD-2.51) > 1e-9 {
		t.Errorf("always: got %d requests, $%.4f; want 201, $2.51", always.Requests, always.CostUSD)
	}
	if none := EstimateLikesAPI(0, RelikeAlways, DefaultPricing); none.CostUSD != 0 || none.Requests != 0 {
		t.Errorf("no likes should cost nothing, got %+v", none)
	}
}

func TestEstimateWeb(t *testing.T) {
	d := DefaultWebLimits // 1s delay + 0.4s request = 1.4s per item, 200 per 15m
	slow := WebLimits{Delay: 5 * time.Second, RequestsPerWindow: 200, Window: 15 * time.Minute}
	tests := []struct {
		name string
		got  Estimate
		reqs int
		want time.Duration
	}{
		{"no items", EstimatePostsWeb(0, d), 0, 0},
		{"zero limits: delay only", EstimatePostsWeb(90, WebLimits{Delay: 2 * time.Second}), 90, 3 * time.Minute},
		{"under the limit", EstimatePostsWeb(5, d), 5, 7 * time.Second},
		{"exactly the limit", EstimatePostsWeb(200, d), 200, 4*time.Minute + 40*time.Second},
		{"one over the limit waits a window", EstimatePostsWeb(201, d), 201, 15*time.Minute + 1400*time.Millisecond},
		// The real run: 2,243 items hit the limit 11 times.
		{"real archive", EstimatePostsWeb(2243, d), 2243, 11*15*time.Minute + 43*1400*time.Millisecond},
		// 200 items at 5s take longer than the window, so the limit never bites.
		{"pace slower than the limit", EstimatePostsWeb(400, slow), 400, 400 * 5 * time.Second},
		{"likes auto like posts", EstimateLikesWeb(201, RelikeAuto, d), 201, 15*time.Minute + 1400*time.Millisecond},
		{"likes never like posts", EstimateLikesWeb(5, RelikeNever, d), 5, 7 * time.Second},
		{"likes always: zero limits", EstimateLikesWeb(90, RelikeAlways, WebLimits{Delay: 2 * time.Second}), 180, 6 * time.Minute},
		// Like and unlike each count against their own limit: 201 of each.
		{"likes always over the limit", EstimateLikesWeb(201, RelikeAlways, d), 402, 15*time.Minute + 2800*time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got.Mode != "web" || tt.got.CostUSD != 0 {
				t.Errorf("got mode %q cost $%.2f, want web $0", tt.got.Mode, tt.got.CostUSD)
			}
			if tt.got.Requests != tt.reqs {
				t.Errorf("requests = %d, want %d", tt.got.Requests, tt.reqs)
			}
			if tt.got.Duration != tt.want {
				t.Errorf("duration = %s, want %s", tt.got.Duration, tt.want)
			}
		})
	}
}

func TestEstimateWebNote(t *testing.T) {
	if n := EstimatePostsWeb(1, DefaultWebLimits).Note; !strings.Contains(n, "1s between items, 200 per 15m") {
		t.Errorf("default note = %q, want the delay and the rate limit", n)
	}
	if n := EstimatePostsWeb(1, WebLimits{Delay: 3 * time.Second}).Note; !strings.HasSuffix(n, "3s between items") {
		t.Errorf("unlimited note = %q, want no rate limit", n)
	}
	if n := EstimateLikesWeb(1, RelikeAlways, DefaultWebLimits).Note; !strings.HasSuffix(n, ", like + unlike each") {
		t.Errorf("always note = %q", n)
	}
}

func TestMoney(t *testing.T) {
	for in, want := range map[float64]string{0: "0.00", 10.000000000000002: "10.00", 1234.5: "1,234.50"} {
		if got := Money(in); got != want {
			t.Errorf("Money(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestPostsLikesAndSelect(t *testing.T) {
	a := &archive.Archive{
		Tweets: []archive.Tweet{
			{ID: "1", Text: "RT @x: hi"},
			{ID: "2", Text: "reply", InReplyTo: "9"},
			{ID: "3", Text: "post"},
		},
		Likes: []archive.Like{{TweetID: "4"}},
	}
	posts := Posts(a)
	for i, k := range PostKinds {
		if posts[i].Kind != k {
			t.Fatalf("post %d kind = %s, want %s", i, posts[i].Kind, k)
		}
	}
	if likes := Likes(a); len(likes) != 1 || likes[0].Key() != "like:4" {
		t.Errorf("Likes = %+v", likes)
	}

	kinds, err := ParseKinds("posts, reposts")
	if err != nil {
		t.Fatal(err)
	}
	done := func(key string) bool { return key == "post:3" }
	if got := Select(posts, kinds, done, 0); len(got) != 1 || got[0].Key() != "repost:1" {
		t.Errorf("Select = %+v, want only repost:1", got)
	}

	for _, bad := range []string{"likes", "bookmarks", ""} {
		if _, err := ParseKinds(bad); err == nil {
			t.Errorf("ParseKinds(%q): expected error", bad)
		}
	}
}

// fakeLikes simulates X: liked holds the posts X currently considers liked;
// stale posts are in the archive but X says they aren't liked; missing posts
// were deleted.
type fakeLikes struct {
	liked   map[string]bool
	missing map[string]bool
	calls   []string
	limitOn string // return one rate limit on this call
}

func (f *fakeLikes) Like(_ context.Context, id string) error {
	f.calls = append(f.calls, "like "+id)
	if f.missing[id] {
		return ErrGone
	}
	if f.liked[id] {
		return ErrAlreadyLiked
	}
	f.liked[id] = true
	return nil
}

func (f *fakeLikes) Unlike(_ context.Context, id string) error {
	f.calls = append(f.calls, "unlike "+id)
	if f.limitOn == "unlike "+id {
		f.limitOn = ""
		return &RateLimitError{}
	}
	if !f.liked[id] {
		return ErrNotLiked
	}
	delete(f.liked, id)
	return nil
}

func TestUnliker(t *testing.T) {
	cases := []struct {
		mode      Relike
		id        string
		wantErr   error
		wantCalls int
	}{
		{RelikeNever, "liked", nil, 1},
		{RelikeNever, "stale", ErrGone, 1},
		{RelikeAuto, "liked", nil, 1},
		{RelikeAuto, "stale", nil, 3}, // unlike, like, unlike
		{RelikeAuto, "deleted", ErrGone, 2},
		{RelikeAlways, "liked", nil, 2}, // like (already liked), unlike
		{RelikeAlways, "stale", nil, 2},
		{RelikeAlways, "deleted", ErrGone, 1},
	}
	for _, c := range cases {
		f := &fakeLikes{liked: map[string]bool{"liked": true}, missing: map[string]bool{"deleted": true}}
		err := Unliker(f, c.mode, 0)(t.Context(), Item{Kind: KindLike, ID: c.id})
		if (c.wantErr == nil && err != nil) || (c.wantErr != nil && !errors.Is(err, c.wantErr)) {
			t.Errorf("%s/%s: err = %v, want %v", c.mode, c.id, err, c.wantErr)
		}
		if len(f.calls) != c.wantCalls {
			t.Errorf("%s/%s: calls = %v, want %d", c.mode, c.id, f.calls, c.wantCalls)
		}
		if f.liked[c.id] {
			t.Errorf("%s/%s: post is still liked", c.mode, c.id)
		}
	}
}

func TestUnlikerPausesBetweenLikeAndUnlike(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLikes{liked: map[string]bool{}}
		start := time.Now()
		if err := Unliker(f, RelikeAlways, 3*time.Second)(t.Context(), Item{Kind: KindLike, ID: "stale"}); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 3*time.Second {
			t.Errorf("elapsed = %s, want 3s", elapsed)
		}
	})
}

func TestUnlikerSurvivesRateLimitBetweenLikeAndUnlike(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeLikes{liked: map[string]bool{}, limitOn: "unlike stale"}
		r := &Runner{Action: Unliker(f, RelikeAlways, 0), State: memState{}, Out: io.Discard}
		res, err := r.Run(t.Context(), []Item{{Kind: KindLike, ID: "stale"}})
		if err != nil || res.Removed != 1 {
			t.Fatalf("res = %+v, err = %v; want 1 removed", res, err)
		}
		if f.liked["stale"] {
			t.Errorf("post left liked after retry; calls = %v", f.calls)
		}
	})
}

func TestParseRelike(t *testing.T) {
	for _, s := range []string{"auto", "always", "never"} {
		if r, err := ParseRelike(s); err != nil || string(r) != s {
			t.Errorf("ParseRelike(%q) = %q, %v", s, r, err)
		}
	}
	if _, err := ParseRelike("sometimes"); err == nil {
		t.Error("expected error for unknown mode")
	}
}

type memState map[string]string

func (m memState) Record(key, status string) error { m[key] = status; return nil }

func TestRunner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		errs := map[string][]error{
			"2": {&RateLimitError{Reset: start.Add(time.Minute)}},
			"3": {ErrGone},
			"4": {errors.New("boom")},
		}
		st := memState{}
		var progress bytes.Buffer
		r := &Runner{
			Action: func(_ context.Context, it Item) error {
				e := errs[it.ID]
				if len(e) == 0 {
					return nil
				}
				errs[it.ID] = e[1:]
				return e[0]
			},
			State: st,
			Delay: time.Second,
			Out:   &progress,
			Spent: func() float64 { return 0.02 },
		}
		in := []Item{{Kind: KindPost, ID: "1"}, {Kind: KindPost, ID: "2"}, {Kind: KindPost, ID: "3"}, {Kind: KindPost, ID: "4"}}

		res, err := r.Run(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		if res.Removed != 2 || res.Gone != 1 || res.Failed != 1 {
			t.Errorf("result = %+v, want 2 removed, 1 gone, 1 failed", res)
		}
		// Item 1, 1s pause, item 2 is rate limited until start+1m and resumes
		// 2s after that, then 1s pauses before items 3 and 4.
		if elapsed, want := time.Since(start), time.Minute+2*time.Second+2*time.Second; elapsed != want {
			t.Errorf("elapsed = %s, want %s", elapsed, want)
		}
		if st["post:3"] != "gone" || st["post:1"] != "removed" {
			t.Errorf("state = %v", st)
		}
		if _, ok := st["post:4"]; ok {
			t.Error("failed item must not be recorded, so a rerun retries it")
		}
		for _, want := range []string{"[4/4] removed 2", "rate limited", "failed post 4: boom", "spent ≈ $0.02"} {
			if !strings.Contains(progress.String(), want) {
				t.Errorf("progress output missing %q:\n%s", want, progress.String())
			}
		}
	})
}

func TestRunnerStopsOnFatal(t *testing.T) {
	calls := 0
	r := &Runner{
		Action: func(context.Context, Item) error { calls++; return fmt.Errorf("%w: bad credentials", ErrFatal) },
		State:  memState{},
		Out:    io.Discard,
	}
	_, err := r.Run(t.Context(), []Item{{ID: "1"}, {ID: "2"}})
	if !errors.Is(err, ErrFatal) || calls != 1 {
		t.Errorf("err = %v after %d calls, want fatal after 1", err, calls)
	}
}

func TestRunnerStopsAfterConsecutiveFailures(t *testing.T) {
	calls := 0
	r := &Runner{
		Action:                 func(context.Context, Item) error { calls++; return errors.New("boom") },
		State:                  memState{},
		Out:                    io.Discard,
		MaxConsecutiveFailures: 3,
	}
	res, err := r.Run(t.Context(), make([]Item, 10))
	if err == nil || calls != 3 || res.Failed != 3 {
		t.Errorf("err = %v, calls = %d, res = %+v; want stop after 3", err, calls, res)
	}
}

func TestRunnerCancelDuringRateLimitWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		r := &Runner{
			Action: func(context.Context, Item) error {
				return &RateLimitError{Reset: time.Now().Add(15 * time.Minute)}
			},
			State: memState{},
			Out:   io.Discard,
		}
		done := make(chan error, 1)
		go func() {
			_, err := r.Run(ctx, []Item{{ID: "1"}})
			done <- err
		}()
		time.Sleep(time.Minute)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
}

type brokenWriter struct{}

var errBroken = errors.New("broken pipe")

func (brokenWriter) Write([]byte) (int, error) { return 0, errBroken }

func TestRunnerStopsWhenProgressCannotBeWritten(t *testing.T) {
	calls := 0
	r := &Runner{
		Action: func(context.Context, Item) error { calls++; return nil },
		State:  memState{},
		Out:    brokenWriter{},
	}
	_, err := r.Run(t.Context(), []Item{{ID: "1"}, {ID: "2"}})
	if !errors.Is(err, errBroken) || calls != 1 {
		t.Errorf("err = %v after %d calls, want broken pipe after 1", err, calls)
	}
}

func FuzzParseKinds(f *testing.F) {
	for _, s := range []string{"all", "posts,replies", " Reposts , tweets", "likes", "", ",,"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		kinds, err := ParseKinds(s)
		if err != nil {
			return
		}
		if len(kinds) == 0 || kinds[KindLike] {
			t.Fatalf("ParseKinds(%q) = %v", s, kinds)
		}
	})
}

func TestFollows(t *testing.T) {
	items := Follows([]userlist.User{{Handle: "jack"}, {ID: "12"}})
	if len(items) != 2 || items[0].Key() != "follow:@jack" || items[1].Key() != "follow:12" ||
		items[0].User.Handle != "jack" || items[1].User.ID != "12" {
		t.Errorf("Follows = %+v", items)
	}
	for _, bad := range []string{"follows", "following"} {
		if _, err := ParseKinds(bad); err == nil || !strings.Contains(err.Error(), "xscrub unfollow") {
			t.Errorf("ParseKinds(%q): err = %v, want a pointer to xscrub unfollow", bad, err)
		}
	}
}

func TestEstimateFollows(t *testing.T) {
	// 100 unfollows + 40 handle lookups + 1 lookup of your own ID.
	e := EstimateFollowsAPI(100, 40, DefaultPricing)
	if e.Requests != 141 || math.Abs(e.CostUSD-1.41) > 1e-9 {
		t.Errorf("got %d requests, $%.4f; want 141, $1.41", e.Requests, e.CostUSD)
	}
	if want := time.Duration(1) * 15 * time.Minute; e.Duration != want {
		t.Errorf("duration = %s, want %s", e.Duration, want)
	}
	if !strings.Contains(e.Note, "per @handle lookup") {
		t.Errorf("note %q should mention lookups", e.Note)
	}
	if ids := EstimateFollowsAPI(10, 0, DefaultPricing); strings.Contains(ids.Note, "lookup") || ids.Requests != 11 {
		t.Errorf("IDs only: %+v", ids)
	}
	if none := EstimateFollowsAPI(0, 0, DefaultPricing); none.CostUSD != 0 || none.Requests != 0 {
		t.Errorf("no follows should cost nothing, got %+v", none)
	}
	if w := EstimateFollowsWeb(10, DefaultWebLimits); w != EstimatePostsWeb(10, DefaultWebLimits) {
		t.Errorf("web follows = %+v, want the same pacing as posts", w)
	}
}

func TestHumanAndShort(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                           "<1m",
		59 * time.Second:            "<1m",
		time.Minute:                 "1m",
		45 * time.Minute:            "45m",
		time.Hour:                   "1h 00m",
		3*time.Hour + 5*time.Minute: "3h 05m",
	} {
		if got := Human(d); got != want {
			t.Errorf("Human(%s) = %q, want %q", d, got, want)
		}
	}
	for d, want := range map[time.Duration]string{
		time.Second:      "1s",
		15 * time.Minute: "15m",
		time.Hour:        "1h",
	} {
		if got := short(d); got != want {
			t.Errorf("short(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestSelectLimit(t *testing.T) {
	items := []Item{{Kind: KindPost, ID: "1"}, {Kind: KindPost, ID: "2"}, {Kind: KindPost, ID: "3"}}
	if got := Select(items, nil, nil, 2); len(got) != 2 || got[1].ID != "2" {
		t.Errorf("Select limit 2 = %+v", got)
	}
}

type failingRecorder struct{ err error }

func (f failingRecorder) Record(string, string) error { return f.err }

func TestRunnerStateErrorsAndCanceledContext(t *testing.T) {
	// Canceled context before first item executes no actions.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called := false
	r := &Runner{
		Action: func(context.Context, Item) error { called = true; return nil },
		State:  memState{},
		Out:    io.Discard,
	}
	if _, err := r.Run(ctx, []Item{{Kind: KindPost, ID: "1"}}); !errors.Is(err, context.Canceled) || called {
		t.Errorf("canceled run: err = %v, called = %v", err, called)
	}

	// Recording failure stops immediately on both removed and gone paths.
	saveErr := errors.New("disk full")
	for _, actErr := range []error{nil, ErrGone} {
		r := &Runner{
			Action: func(context.Context, Item) error { return actErr },
			State:  failingRecorder{err: saveErr},
			Out:    io.Discard,
		}
		if _, err := r.Run(t.Context(), []Item{{Kind: KindPost, ID: "1"}}); !errors.Is(err, saveErr) {
			t.Errorf("actErr=%v: err = %v, want %v", actErr, err, saveErr)
		}
	}

	// RateLimitError.Error formats the reset time.
	if msg := (&RateLimitError{Reset: time.Unix(0, 0).UTC()}).Error(); !strings.Contains(msg, "rate limited until") {
		t.Errorf("RateLimitError.Error() = %q", msg)
	}
}

func TestPrintCountsAndEstimatesErrors(t *testing.T) {
	if err := PrintCounts(brokenWriter{}, []Item{{Kind: KindPost, ID: "1"}}, PostKinds); !errors.Is(err, errBroken) {
		t.Errorf("PrintCounts err = %v, want %v", err, errBroken)
	}
	if err := PrintEstimates(brokenWriter{}, EstimatePostsAPI(1, DefaultPricing)); !errors.Is(err, errBroken) {
		t.Errorf("PrintEstimates err = %v, want %v", err, errBroken)
	}
}
