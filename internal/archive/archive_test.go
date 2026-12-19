package archive

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func writeZip(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOpenZipAndDir(t *testing.T) {
	files := map[string]string{
		"data/tweet.js": `window.YTD.tweet.part0 = [
  {"tweet": {"id": "10", "full_text": "legacy id field"}},
  {"tweet": {"id_str": "", "full_text": "empty id skipped"}}
];`,
		"data/tweets-part1.js": `window.YTD.tweets.part1 = [
  {"tweet": {"id_str": "20", "full_text": "newer"}}
]`,
		"data/like.js": `window.YTD.like.part0 = [
  {"like": {"tweetId": "5", "fullText": "a"}},
  {"like": {"tweetId": ""}}
]`,
		"data/like-part1.js": `window.YTD.like.part1 = [
  {"like": {"tweetId": "5", "fullText": "dup"}},
  {"like": {"tweetId": "12", "fullText": "b"}}
]`,
	}

	zipPath := writeZip(t, files)
	a, err := Open(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Tweets) != 2 || a.Tweets[0].ID != "20" || a.Tweets[1].ID != "10" {
		t.Errorf("zip tweets = %+v, want [20, 10]", a.Tweets)
	}
	if len(a.Likes) != 2 || a.Likes[0].TweetID != "12" || a.Likes[1].TweetID != "5" {
		t.Errorf("zip likes = %+v, want [12, 5]", a.Likes)
	}

	// Extracted directory path.
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err = os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	aDir, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(aDir.Tweets) != len(a.Tweets) || len(aDir.Likes) != len(a.Likes) {
		t.Errorf("dir archive mismatch: %+v vs %+v", aDir, a)
	}
}

func TestOpenRejectsInvalidInputs(t *testing.T) {
	if _, err := Open(filepath.Join(t.TempDir(), "missing.zip")); err == nil {
		t.Error("expected error for missing path")
	}
	badZip := filepath.Join(t.TempDir(), "corrupt.zip")
	if err := os.WriteFile(badZip, []byte("not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(badZip); err == nil {
		t.Error("expected error for corrupt zip")
	}
	for name, fsys := range map[string]fstest.MapFS{
		"no equals":  {"data/tweets.js": {Data: []byte("no assignment")}},
		"bad tweets": {"data/tweets.js": {Data: []byte("window.YTD.tweets.part0 = {bad json")}},
		"bad likes":  {"data/like.js": {Data: []byte("window.YTD.like.part0 = {bad json")}},
	} {
		if _, err := Load(fsys); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestLoad(t *testing.T) {
	fsys := fstest.MapFS{
		"data/tweets.js": {Data: []byte(`window.YTD.tweets.part0 = [
  {"tweet": {"id_str": "100", "full_text": "hello world"}},
  {"tweet": {"id_str": "300", "full_text": "a reply", "in_reply_to_status_id_str": "42"}}
]`)},
		"data/tweets-part1.js": {Data: []byte(`window.YTD.tweets.part1 = [
  {"tweet": {"id_str": "2000", "full_text": "RT @someone: their post"}},
  {"tweet": {"id_str": "100", "full_text": "duplicate"}}
]`)},
		"data/like.js": {Data: []byte(`window.YTD.like.part0 = [
  {"like": {"tweetId": "7", "fullText": "liked"}},
  {"like": {"tweetId": "9"}}
]`)},
		"data/tweet-headers.js": {Data: []byte(`not parsed`)},
	}

	a, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}

	if got := len(a.Tweets); got != 3 {
		t.Fatalf("tweets = %d, want 3", got)
	}
	if a.Tweets[0].ID != "2000" || !a.Tweets[0].IsRepost() {
		t.Errorf("first tweet = %+v, want newest repost 2000", a.Tweets[0])
	}
	if a.Tweets[1].ID != "300" || !a.Tweets[1].IsReply() {
		t.Errorf("second tweet = %+v, want reply 300", a.Tweets[1])
	}
	if a.Tweets[2].IsReply() || a.Tweets[2].IsRepost() {
		t.Errorf("third tweet = %+v, want plain post", a.Tweets[2])
	}
	if got := len(a.Likes); got != 2 || a.Likes[0].TweetID != "9" {
		t.Errorf("likes = %+v, want 2 newest first", a.Likes)
	}
}

func TestLoadRejectsNonArchive(t *testing.T) {
	if _, err := Load(fstest.MapFS{"readme.txt": {}}); err == nil {
		t.Fatal("expected error for folder without data/")
	}
	if _, err := Load(fstest.MapFS{"data/other.js": {}}); err == nil {
		t.Fatal("expected error for data/ without tweets or likes")
	}
}

func FuzzLoad(f *testing.F) {
	f.Add([]byte(`window.YTD.tweets.part0 = [{"tweet":{"id_str":"1","full_text":"hi"}}]`),
		[]byte(`window.YTD.like.part0 = [{"like":{"tweetId":"2"}}]`))
	f.Add([]byte(`window.YTD.tweets.part0 = [];`), []byte(`=`))
	f.Add([]byte(`no equals sign`), []byte(`window.YTD.like.part0 = {"not":"an array"}`))
	f.Fuzz(func(t *testing.T, tweets, likes []byte) {
		a, err := Load(fstest.MapFS{
			"data/tweets.js": {Data: tweets},
			"data/like.js":   {Data: likes},
		})
		if err != nil {
			return
		}
		seen := map[string]bool{}
		for _, tw := range a.Tweets {
			if tw.ID == "" || seen[tw.ID] {
				t.Fatalf("empty or duplicate tweet ID %q", tw.ID)
			}
			seen[tw.ID] = true
		}
		for _, l := range a.Likes {
			if l.TweetID == "" {
				t.Fatal("empty like ID")
			}
		}
	})
}
