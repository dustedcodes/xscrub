package purge

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrNotLiked means X says the post isn't currently liked. For likes from
	// the archive this usually means a stale like: X still counts it, but
	// unliking does nothing until the post is liked again.
	ErrNotLiked = errors.New("not currently liked")
	// ErrAlreadyLiked means a like request found the post already liked.
	ErrAlreadyLiked = errors.New("already liked")
)

// Relike controls the like-then-unlike workaround for stale likes.
type Relike string

const (
	// RelikeNever only sends an unlike.
	RelikeNever Relike = "never"
	// RelikeAuto unlikes, and if X says the post isn't liked, likes it
	// again and then unlikes it.
	RelikeAuto Relike = "auto"
	// RelikeAlways likes every post again before unliking it. This is the
	// most thorough option and doubles the requests (and in API mode, more
	// than doubles the cost).
	RelikeAlways Relike = "always"
)

// ParseRelike parses never, auto or always.
func ParseRelike(s string) (Relike, error) {
	switch r := Relike(s); r {
	case RelikeNever, RelikeAuto, RelikeAlways:
		return r, nil
	}
	return "", fmt.Errorf("unknown -relike %q (use auto, always or never)", s)
}

// LikeClient likes and unlikes posts.
//
// Unlike returns ErrNotLiked when X reports the post isn't liked. Like
// returns ErrGone when the post no longer exists, and may return
// ErrAlreadyLiked.
type LikeClient interface {
	Like(ctx context.Context, postID string) error
	Unlike(ctx context.Context, postID string) error
}

// Unliker returns the action that removes one like.
//
// The action can safely be retried after a rate limit at any step: re-liking
// a liked post is harmless, and the item is only recorded as done after the
// final unlike.
func Unliker(c LikeClient, mode Relike, pause time.Duration) func(context.Context, Item) error {
	relike := func(ctx context.Context, id string) error {
		if err := c.Like(ctx, id); err != nil && !errors.Is(err, ErrAlreadyLiked) {
			return err
		}
		if pause > 0 {
			if err := sleep(ctx, pause); err != nil {
				return err
			}
		}
		err := c.Unlike(ctx, id)
		if errors.Is(err, ErrNotLiked) {
			return ErrGone
		}
		return err
	}

	return func(ctx context.Context, it Item) error {
		switch mode {
		case RelikeAlways:
			return relike(ctx, it.ID)
		case RelikeAuto:
			err := c.Unlike(ctx, it.ID)
			if errors.Is(err, ErrNotLiked) {
				return relike(ctx, it.ID)
			}
			return err
		default:
			err := c.Unlike(ctx, it.ID)
			if errors.Is(err, ErrNotLiked) {
				return ErrGone
			}
			return err
		}
	}
}
