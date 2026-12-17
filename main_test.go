package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	for _, args := range [][]string{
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
