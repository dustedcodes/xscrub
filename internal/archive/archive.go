// Package archive reads the posts and likes listed in an X data archive
// ("Download an archive of your data"), either as the downloaded .zip or as
// an extracted folder.
package archive

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Tweet is a post, reply or repost authored by the archive owner.
type Tweet struct {
	ID        string
	Text      string
	InReplyTo string
	CreatedAt string
}

// IsRepost reports whether the tweet is a repost (retweet) of someone else's post.
func (t Tweet) IsRepost() bool { return strings.HasPrefix(t.Text, "RT @") }

// IsReply reports whether the tweet is a reply to another post.
func (t Tweet) IsReply() bool { return t.InReplyTo != "" }

// Like is a post the archive owner has liked.
type Like struct {
	TweetID string
	Text    string
}

// Archive holds everything xscrub needs from an X data archive.
type Archive struct {
	Tweets []Tweet
	Likes  []Like
}

var (
	tweetFile = regexp.MustCompile(`^tweets?(-part\d+)?\.js$`)
	likeFile  = regexp.MustCompile(`^like(-part\d+)?\.js$`)
)

// Open reads an archive from a .zip file or an extracted folder.
func Open(p string) (a *Archive, err error) {
	info, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return Load(os.DirFS(p))
	}
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil, fmt.Errorf("open archive %s: %w", p, err)
	}
	defer func() {
		if cerr := zr.Close(); cerr != nil && err == nil {
			a, err = nil, fmt.Errorf("close archive %s: %w", p, cerr)
		}
	}()
	return Load(&zr.Reader)
}

// Load reads an archive from a file system whose root contains the data/ folder.
func Load(fsys fs.FS) (*Archive, error) {
	entries, err := fs.ReadDir(fsys, "data")
	if err != nil {
		return nil, fmt.Errorf("no data/ folder found, is this an X archive? (%w)", err)
	}

	a := &Archive{}
	seenTweets := map[string]bool{}
	seenLikes := map[string]bool{}
	found := false

	for _, e := range entries {
		name := e.Name()
		file := path.Join("data", name)
		switch {
		case tweetFile.MatchString(name):
			found = true
			var rows []struct {
				Tweet struct {
					ID        string `json:"id"`
					IDStr     string `json:"id_str"`
					FullText  string `json:"full_text"`
					InReplyTo string `json:"in_reply_to_status_id_str"`
					CreatedAt string `json:"created_at"`
				} `json:"tweet"`
			}
			if err := readYTD(fsys, file, &rows); err != nil {
				return nil, err
			}
			for _, r := range rows {
				id := r.Tweet.IDStr
				if id == "" {
					id = r.Tweet.ID
				}
				if id == "" || seenTweets[id] {
					continue
				}
				seenTweets[id] = true
				a.Tweets = append(a.Tweets, Tweet{
					ID:        id,
					Text:      r.Tweet.FullText,
					InReplyTo: r.Tweet.InReplyTo,
					CreatedAt: r.Tweet.CreatedAt,
				})
			}
		case likeFile.MatchString(name):
			found = true
			var rows []struct {
				Like struct {
					TweetID  string `json:"tweetId"`
					FullText string `json:"fullText"`
				} `json:"like"`
			}
			if err := readYTD(fsys, file, &rows); err != nil {
				return nil, err
			}
			for _, r := range rows {
				id := r.Like.TweetID
				if id == "" || seenLikes[id] {
					continue
				}
				seenLikes[id] = true
				a.Likes = append(a.Likes, Like{TweetID: id, Text: r.Like.FullText})
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("data/ contains no tweets.js or like.js, is this an X archive?")
	}

	// Newest first, so a partial run removes the most visible items first.
	sort.SliceStable(a.Tweets, func(i, j int) bool { return newer(a.Tweets[i].ID, a.Tweets[j].ID) })
	sort.SliceStable(a.Likes, func(i, j int) bool { return newer(a.Likes[i].TweetID, a.Likes[j].TweetID) })
	return a, nil
}

// readYTD decodes a "window.YTD.<name>.partN = [...]" archive file.
func readYTD(fsys fs.FS, name string, v any) error {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return err
	}
	_, payload, found := bytes.Cut(b, []byte("="))
	if !found {
		return fmt.Errorf("%s: unexpected format", name)
	}
	payload = bytes.TrimRight(bytes.TrimSpace(payload), ";")
	if err := json.Unmarshal(payload, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// newer compares numeric snowflake IDs without parsing them.
func newer(a, b string) bool {
	if len(a) != len(b) {
		return len(a) > len(b)
	}
	return a > b
}
