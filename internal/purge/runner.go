package purge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

var (
	// ErrGone means there is nothing left to remove (the post was already
	// deleted, or the like already undone).
	ErrGone = errors.New("already gone")
	// ErrFatal wraps errors that will fail every request, such as rejected
	// credentials or an exhausted API balance. The run stops on them.
	ErrFatal = errors.New("fatal")
)

// RateLimitError asks the runner to wait until Reset and try again.
type RateLimitError struct{ Reset time.Time }

func (e *RateLimitError) Error() string {
	return "rate limited until " + e.Reset.Format(time.TimeOnly)
}

// ResetFromHeader reads X's x-rate-limit-reset header (Unix seconds), or
// falls back to now+fallback.
func ResetFromHeader(h http.Header, now time.Time, fallback time.Duration) time.Time {
	if s := h.Get("x-rate-limit-reset"); s != "" {
		if secs, err := strconv.ParseInt(s, 10, 64); err == nil {
			return time.Unix(secs, 0)
		}
	}
	return now.Add(fallback)
}

// Snippet shortens a response body for error messages.
func Snippet(b []byte) string {
	const max = 300
	if len(b) > max {
		return string(b[:max]) + "…"
	}
	return string(b)
}

// Recorder persists finished items so an interrupted run can resume.
type Recorder interface {
	Record(key, status string) error
}

// Runner applies an action to items one by one, waits out rate limits and
// records progress.
type Runner struct {
	// Action removes one item. It returns ErrGone if there was nothing to
	// remove, a *RateLimitError to be retried later, or an ErrFatal error to
	// stop the run.
	Action func(ctx context.Context, it Item) error
	State  Recorder
	Delay  time.Duration // pause between items
	Out    io.Writer
	// Spent reports the API spend so far, for the progress line (optional).
	Spent func() float64
	// MaxConsecutiveFailures stops the run when X keeps failing (0 = never).
	MaxConsecutiveFailures int

	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// Result summarizes a run.
type Result struct {
	Removed, Gone, Failed int
}

// Run processes items in order. It returns early on fatal errors, too many
// consecutive failures or context cancellation; progress made so far is kept.
func (r *Runner) Run(ctx context.Context, items []Item) (Result, error) {
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.Sleep == nil {
		r.Sleep = sleep
	}

	var res Result
	consecutive := 0
	for i, it := range items {
		if err := ctx.Err(); err != nil {
			return res, err
		}

		err := r.withRetry(ctx, it)
		switch {
		case err == nil:
			res.Removed++
			consecutive = 0
			if err := r.State.Record(it.Key(), "removed"); err != nil {
				return res, fmt.Errorf("save progress: %w", err)
			}
		case errors.Is(err, ErrGone):
			res.Gone++
			consecutive = 0
			if err := r.State.Record(it.Key(), "gone"); err != nil {
				return res, fmt.Errorf("save progress: %w", err)
			}
		case errors.Is(err, ErrFatal) || ctx.Err() != nil:
			fmt.Fprintln(r.Out)
			return res, err
		default:
			res.Failed++
			consecutive++
			fmt.Fprintf(r.Out, "\nfailed %s %s: %v\n", it.Kind, it.ID, err)
			if r.MaxConsecutiveFailures > 0 && consecutive >= r.MaxConsecutiveFailures {
				return res, fmt.Errorf("stopping after %d failures in a row: %w", consecutive, err)
			}
		}

		r.progress(i+1, len(items), res)
		if r.Delay > 0 && i < len(items)-1 {
			if err := r.Sleep(ctx, r.Delay); err != nil {
				fmt.Fprintln(r.Out)
				return res, err
			}
		}
	}
	fmt.Fprintln(r.Out)
	return res, nil
}

func (r *Runner) withRetry(ctx context.Context, it Item) error {
	for {
		err := r.Action(ctx, it)
		var rl *RateLimitError
		if !errors.As(err, &rl) {
			return err
		}
		wait := rl.Reset.Sub(r.Now()) + 2*time.Second
		if wait < 5*time.Second {
			wait = 5 * time.Second
		}
		fmt.Fprintf(r.Out, "\nrate limited, resuming in %s at %s\n",
			wait.Round(time.Second), r.Now().Add(wait).Format(time.TimeOnly))
		if err := r.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (r *Runner) progress(done, total int, res Result) {
	line := fmt.Sprintf("\r[%d/%d] removed %d · already gone %d · failed %d",
		done, total, res.Removed, res.Gone, res.Failed)
	if r.Spent != nil {
		line += " · spent ≈ $" + Money(r.Spent())
	}
	fmt.Fprint(r.Out, line+"  ")
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
