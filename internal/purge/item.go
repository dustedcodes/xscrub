// Package purge turns an archive into a list of items to remove, estimates
// what removing them costs, and runs the removal.
package purge

import (
	"fmt"
	"strings"

	"github.com/dustedcodes/xscrub/internal/archive"
	"github.com/dustedcodes/xscrub/internal/userlist"
)

// Kind is the type of thing to remove.
type Kind string

const (
	// KindPost is an original post.
	KindPost Kind = "post"
	// KindReply is a reply to another post.
	KindReply Kind = "reply"
	// KindRepost is a repost (retweet) of someone else's post.
	KindRepost Kind = "repost"
	// KindLike is a like of a post.
	KindLike Kind = "like"
	// KindFollow is an account you follow.
	KindFollow Kind = "follow"
)

// PostKinds are removed by "xscrub purge", in this order. Likes have their
// own command, "xscrub unlike".
var PostKinds = []Kind{KindPost, KindReply, KindRepost}

// Item is one thing to remove: a post to delete, a like to undo or an
// account to unfollow.
type Item struct {
	Kind Kind
	// ID is the post ID; for likes, the ID of the liked post; for follows,
	// User.String() (the numeric user ID, or the @handle).
	ID   string
	Text string
	User userlist.User // for follows, the account to unfollow
}

// Key identifies the item in the progress file.
func (i Item) Key() string { return string(i.Kind) + ":" + i.ID }

// Posts lists the archive's posts, replies and reposts, grouped by kind.
func Posts(a *archive.Archive) []Item {
	byKind := map[Kind][]Item{}
	for _, t := range a.Tweets {
		kind := KindPost
		switch {
		case t.IsRepost():
			kind = KindRepost
		case t.IsReply():
			kind = KindReply
		}
		byKind[kind] = append(byKind[kind], Item{Kind: kind, ID: t.ID, Text: t.Text})
	}
	var items []Item
	for _, k := range PostKinds {
		items = append(items, byKind[k]...)
	}
	return items
}

// Likes lists the archive's likes.
func Likes(a *archive.Archive) []Item {
	items := make([]Item, len(a.Likes))
	for i, l := range a.Likes {
		items[i] = Item{Kind: KindLike, ID: l.TweetID, Text: l.Text}
	}
	return items
}

// Follows lists the accounts to unfollow, in the order given.
func Follows(users []userlist.User) []Item {
	items := make([]Item, len(users))
	for i, u := range users {
		items[i] = Item{Kind: KindFollow, ID: u.String(), User: u}
	}
	return items
}

// ParseKinds parses a comma-separated list of post kinds such as
// "posts,replies", or "all".
func ParseKinds(s string) (map[Kind]bool, error) {
	out := map[Kind]bool{}
	for f := range strings.SplitSeq(s, ",") {
		switch strings.ToLower(strings.TrimSpace(f)) {
		case "":
		case "all":
			for _, k := range PostKinds {
				out[k] = true
			}
		case "post", "posts", "tweet", "tweets":
			out[KindPost] = true
		case "reply", "replies":
			out[KindReply] = true
		case "repost", "reposts", "retweet", "retweets":
			out[KindRepost] = true
		case "like", "likes":
			return nil, fmt.Errorf(`likes are removed with "xscrub unlike"`)
		case "follow", "follows", "following":
			return nil, fmt.Errorf(`follows are removed with "xscrub unfollow"`)
		default:
			return nil, fmt.Errorf("unknown kind %q (use posts, replies, reposts or all)", f)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no kinds selected")
	}
	return out, nil
}

// Select keeps the items of the given kinds that are not done yet, up to
// limit items (0 means no limit). A nil kinds map keeps every kind.
func Select(items []Item, kinds map[Kind]bool, done func(key string) bool, limit int) []Item {
	var out []Item
	for _, it := range items {
		if (kinds != nil && !kinds[it.Kind]) || (done != nil && done(it.Key())) {
			continue
		}
		out = append(out, it)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out
}
