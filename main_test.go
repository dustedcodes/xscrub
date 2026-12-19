package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dustedcodes/xscrub/internal/out"
	"github.com/dustedcodes/xscrub/internal/purge"
	"github.com/dustedcodes/xscrub/internal/state"
	"github.com/dustedcodes/xscrub/internal/userlist"
	"github.com/dustedcodes/xscrub/internal/xapi"
	"github.com/dustedcodes/xscrub/internal/xweb"
)

func writeArchive(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	os.WriteFile(filepath.Join(dir, "data", "tweets.js"), []byte(`window.YTD.tweets.part0 = [
  {"tweet": {"id_str": "1", "full_text": "first post"}},
  {"tweet": {"id_str": "2", "full_text": "RT @a: hi"}}
]`), 0o644)
	os.WriteFile(filepath.Join(dir, "data", "like.js"), []byte(`window.YTD.like.part0 = [
  {"like": {"tweetId": "3", "fullText": "a liked post"}}
]`), 0o644)
	return dir
}

func runCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(args, strings.NewReader(""), &out, &out)
	return out.String(), err
}

func TestEstimateCommand(t *testing.T) {
	dir := writeArchive(t)
	out, err := runCmd(t, "estimate", "-archive", dir, "-relike", "always", "-state", filepath.Join(dir, "s.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Posts: 2 deletes at $0.01. Likes: 1 unlike + 1 like + 1 user lookup.
	for _, want := range []string{"xscrub purge", "$0.02", "xscrub unlike -relike always", "$0.04", "web", "$0.00", "200 per 15m"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestEstimateCommandUsesDelay(t *testing.T) {
	dir := writeArchive(t)
	out, err := runCmd(t, "estimate", "-archive", dir, "-mode", "web", "-delay", "3s", "-state", filepath.Join(dir, "s.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "3s between items, 200 per 15m") {
		t.Errorf("web estimate should use -delay:\n%s", out)
	}
}

func TestPurgeDryRunOnlyListsPosts(t *testing.T) {
	dir := writeArchive(t)
	state := filepath.Join(dir, "s.jsonl")
	out, err := runCmd(t, "purge", "-archive", dir, "-mode", "api", "-dry-run", "-state", state)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "first post") || strings.Contains(out, "a liked post") {
		t.Errorf("purge dry run should list posts but not likes:\n%s", out)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Error("dry run must not create the progress file")
	}
}

func TestUnlikeDryRunOnlyListsLikes(t *testing.T) {
	dir := writeArchive(t)
	out, err := runCmd(t, "unlike", "-archive", dir, "-mode", "web", "-dry-run", "-state", filepath.Join(dir, "s.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "a liked post") || strings.Contains(out, "first post") {
		t.Errorf("unlike dry run should list likes but not posts:\n%s", out)
	}
	if !strings.Contains(out, "notify its author") {
		t.Errorf("unlike should warn that re-liking can notify authors:\n%s", out)
	}
}

func TestFlagErrors(t *testing.T) {
	dir := writeArchive(t)
	users := writeUsers(t, "@jack\n")
	badUsers := writeUsers(t, "@jack\n12345\n")
	for _, args := range [][]string{
		{"estimate"},
		{"unfollow", "-users", users},
		{"unfollow", "-mode", "web"},
		{"unfollow", "-users", badUsers, "-mode", "web", "-dry-run"},
		{"unfollow", "-users", filepath.Join(dir, "missing.txt"), "-mode", "web", "-dry-run"},
		{"unfollow", "-archive", dir, "-users", users, "-mode", "web"},
		{"purge", "-users", users, "-mode", "web"},
		{"purge", "-archive", dir},
		{"unlike", "-archive", dir},
		{"purge", "-archive", dir, "-mode", "web", "-only", "likes"},
		{"unlike", "-archive", dir, "-mode", "web", "-relike", "sometimes"},
	} {
		if _, err := runCmd(t, args...); err == nil {
			t.Errorf("%v: expected error", args)
		}
	}
}

func writeUsers(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "users.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUnfollowDryRunListsUsers(t *testing.T) {
	users := writeUsers(t, "# unfollow these\n@Jack\nhttps://x.com/nasa\nid:12\n@jack\n")
	state := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(state, []byte(`{"key":"follow:12","status":"removed"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runCmd(t, "unfollow", "-users", users, "-mode", "api", "-dry-run", "-state", state)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"follows         2", "@jack", "@nasa", "2 accounts are given by @handle"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "follow  12") {
		t.Errorf("an account recorded in the progress file should be skipped:\n%s", out)
	}
	// 2 unfollows + 2 handle lookups + your own ID.
	if !strings.Contains(out, "$0.05") {
		t.Errorf("api estimate should include the lookups:\n%s", out)
	}
}

func TestUnfollowNothingLeft(t *testing.T) {
	users := writeUsers(t, "# empty\n")
	out, err := runCmd(t, "unfollow", "-users", users, "-mode", "web", "-state", filepath.Join(t.TempDir(), "s.jsonl"))
	if err != nil || !strings.Contains(out, "Nothing left to unfollow") {
		t.Errorf("out = %q, err = %v", out, err)
	}
}

func TestUnfollowChecksTokenScopesBeforeConfirming(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token.json")
	t.Setenv("XSCRUB_TOKEN_FILE", path)
	// A token from before unfollow existed.
	if err := saveToken(path, &xapi.Token{ClientID: "cid", AccessToken: "a", Scope: "tweet.read tweet.write users.read like.write offline.access"}); err != nil {
		t.Fatal(err)
	}
	users := writeUsers(t, "@jack\n")
	state := filepath.Join(t.TempDir(), "s.jsonl")
	out, err := runCmd(t, "unfollow", "-users", users, "-mode", "api", "-state", state)
	if err == nil || !strings.Contains(err.Error(), "follows.write") || !strings.Contains(err.Error(), "xscrub login") {
		t.Errorf("err = %v, want a hint to log in again for follows.write", err)
	}
	if strings.Contains(out, "Type \"unfollow\"") {
		t.Errorf("the scope check must come before the confirmation prompt:\n%s", out)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Error("a failed credential check must not create the progress file")
	}
}

func TestEstimateUsersOnly(t *testing.T) {
	users := writeUsers(t, "@a\nid:1\n")
	out, err := runCmd(t, "estimate", "-users", users, "-state", filepath.Join(t.TempDir(), "s.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// 2 unfollows + 1 handle lookup + your own ID.
	for _, want := range []string{"xscrub unfollow", "follows         2", "$0.04", "web"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "xscrub purge") {
		t.Errorf("without -archive there should be no posts section:\n%s", out)
	}
}

func TestEstimateArchiveAndUsers(t *testing.T) {
	dir := writeArchive(t)
	users := writeUsers(t, "@a\n")
	out, err := runCmd(t, "estimate", "-archive", dir, "-users", users, "-state", filepath.Join(dir, "s.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"xscrub purge", "xscrub unlike", "xscrub unfollow"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestRunDispatch(t *testing.T) {
	if got, err := runCmd(t); err != nil || !strings.Contains(got, "Usage:") {
		t.Errorf("no args: got %q, err %v", got, err)
	}
	for _, flag := range []string{"version", "-version", "--version"} {
		if got, err := runCmd(t, flag); err != nil || strings.TrimSpace(got) != version {
			t.Errorf("%s: got %q, err %v", flag, got, err)
		}
	}
	for _, flag := range []string{"help", "-h", "--help"} {
		if got, err := runCmd(t, flag); err != nil || !strings.Contains(got, "Usage:") {
			t.Errorf("%s: got %q, err %v", flag, got, err)
		}
	}
	if _, err := runCmd(t, "bogus"); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("bogus command: err = %v", err)
	}
}

func TestConfirm(t *testing.T) {
	j := job{verb: "delete", items: make([]purge.Item, 2)}
	var buf bytes.Buffer
	if err := confirm(out.New(&buf), strings.NewReader("delete\n"), j); err != nil {
		t.Errorf("exact verb: %v", err)
	}
	if !strings.Contains(buf.String(), `Type "delete"`) {
		t.Errorf("prompt = %q", buf.String())
	}
	for _, input := range []string{"yes\n", "DELETE\n", ""} {
		buf.Reset()
		if err := confirm(out.New(&buf), strings.NewReader(input), j); err == nil || err.Error() != "aborted" {
			t.Errorf("input %q: err = %v, want aborted", input, err)
		}
	}
}

func TestPreview(t *testing.T) {
	if got := preview("  hello\n\tworld  "); got != "hello world" {
		t.Errorf("preview whitespace = %q", got)
	}
	long := strings.Repeat("é", 80)
	got := preview(long)
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || len([]rune(got)) != 60 {
		t.Errorf("preview long = %q (runes=%d)", got, len([]rune(got)))
	}
}

func TestNewWebClientEnvOverridesAndValidation(t *testing.T) {
	t.Setenv("XSCRUB_AUTH_TOKEN", "")
	t.Setenv("XSCRUB_CT0", "")
	if _, err := newWebClient(t.Context(), []string{xweb.OpDeleteTweet}); err == nil {
		t.Error("expected error when web cookies are missing")
	}

	t.Setenv("XSCRUB_AUTH_TOKEN", "auth")
	t.Setenv("XSCRUB_CT0", "csrf")
	t.Setenv("XSCRUB_WEB_BEARER", "bearer")
	t.Setenv("XSCRUB_QID_DELETE_TWEET", "qid123")
	wc, err := newWebClient(t.Context(), []string{xweb.OpDeleteTweet})
	if err != nil {
		t.Fatal(err)
	}
	if wc.Config.Bearer != "bearer" || wc.Config.QueryIDs[xweb.OpDeleteTweet] != "qid123" {
		t.Errorf("web client config = %+v", wc.Config)
	}
}

func TestAbortAtConfirmDoesNotCreateStateFile(t *testing.T) {
	dir := writeArchive(t)
	statePath := filepath.Join(dir, "s.jsonl")
	t.Setenv("XSCRUB_AUTH_TOKEN", "auth")
	t.Setenv("XSCRUB_CT0", "csrf")
	t.Setenv("XSCRUB_WEB_BEARER", "bearer")
	t.Setenv("XSCRUB_QID_DELETE_TWEET", "qid123")

	var stdout, stderr bytes.Buffer
	err := run([]string{"purge", "-archive", dir, "-mode", "web", "-state", statePath},
		strings.NewReader("no\n"), &stdout, &stderr)
	if err == nil || err.Error() != "aborted" {
		t.Fatalf("err = %v, want aborted", err)
	}
	if _, statErr := os.Stat(statePath); !os.IsNotExist(statErr) {
		t.Error("aborting confirmation must not create the progress file")
	}
}

type fakeClient struct {
	errByID map[string]error
}

func (f fakeClient) DeletePost(_ context.Context, id string) error     { return f.errByID[id] }
func (f fakeClient) Like(_ context.Context, id string) error           { return f.errByID[id] }
func (f fakeClient) Unlike(_ context.Context, id string) error         { return f.errByID[id] }
func (f fakeClient) Unfollow(_ context.Context, u userlist.User) error { return f.errByID[u.String()] }

func TestRunJobRecordsProgress(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "s.jsonl")
	j := job{
		opts:  options{statePath: statePath},
		run:   runFlags{mode: "api"},
		verb:  "delete",
		items: []purge.Item{{Kind: purge.KindPost, ID: "1"}, {Kind: purge.KindPost, ID: "2"}, {Kind: purge.KindPost, ID: "3"}},
		action: func(c client) purge.Action {
			return func(ctx context.Context, it purge.Item) error { return c.DeletePost(ctx, it.ID) }
		},
	}
	fc := fakeClient{errByID: map[string]error{"2": purge.ErrGone, "3": errors.New("boom")}}
	var progress bytes.Buffer
	res, err := runJob(t.Context(), j, fc, func() float64 { return 0.01 }, &progress)
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed != 1 || res.Gone != 1 || res.Failed != 1 {
		t.Errorf("res = %+v, want 1 removed, 1 gone, 1 failed", res)
	}
	done, err := state.Read(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !done["post:1"] || !done["post:2"] || done["post:3"] {
		t.Errorf("done = %v, want post:1 and post:2 recorded, post:3 retried", done)
	}
}
