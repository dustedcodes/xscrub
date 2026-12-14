package purge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/dustedcodes/xscrub/internal/out"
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

// Recorder persists finished items so an interrupted run can resume.
type Recorder interface {
	Record(key, status string) error
}

// Action removes one item. It returns ErrGone if there was nothing to
// remove, a *RateLimitError to be retried later, or an ErrFatal error to stop
// the run.
type Action func(ctx context.Context, it Item) error

// Runner applies an action to items one by one, waits out rate limits and
// records progress.
type Runner struct {
	Action Action
	State  Recorder
	Delay  time.Duration // pause between items
	Out    io.Writer     // progress output
	// Spent reports the API spend so far, for the progress line (optional).
	Spent func() float64
	// MaxConsecutiveFailures stops the run when X keeps failing (0 = never).
	MaxConsecutiveFailures int
}

// Result summarizes a run.
type Result struct {
	Removed, Gone, Failed int
}

// Run processes items in order. It returns early on fatal errors, too many
// consecutive failures, a failure to write progress, or context
// cancellation; progress made so far is kept.
func (r *Runner) Run(ctx context.Context, items []Item) (Result, error) {
	o := out.New(r.Out)
	res, err := r.run(ctx, o, items)
	if err != nil {
		o.Println()
	}
	if werr := o.Err(); werr != nil && err == nil {
		err = fmt.Errorf("writing progress: %w", werr)
	}
	return res, err
}

func (r *Runner) run(ctx context.Context, o *out.Writer, items []Item) (Result, error) {
	var res Result
	consecutive := 0
	for i, it := range items {
		if err := ctx.Err(); err != nil {
			return res, err
		}

		actErr := r.withRetry(ctx, o, it)
		switch {
		case actErr == nil:
			res.Removed++
			consecutive = 0
			if err := r.State.Record(it.Key(), "removed"); err != nil {
				return res, fmt.Errorf("save progress: %w", err)
			}
		case errors.Is(actErr, ErrGone):
			res.Gone++
			consecutive = 0
			if err := r.State.Record(it.Key(), "gone"); err != nil {
				return res, fmt.Errorf("save progress: %w", err)
			}
		case errors.Is(actErr, ErrFatal) || ctx.Err() != nil:
			return res, actErr
		default:
			res.Failed++
			consecutive++
			o.Printf("\nfailed %s %s: %v\n", it.Kind, it.ID, actErr)
			if r.MaxConsecutiveFailures > 0 && consecutive >= r.MaxConsecutiveFailures {
				return res, fmt.Errorf("stopping after %d failures in a row: %w", consecutive, actErr)
			}
		}

		r.progress(o, i+1, len(items), res)
		if err := o.Err(); err != nil {
			return res, fmt.Errorf("writing progress: %w", err)
		}
		if r.Delay > 0 && i < len(items)-1 {
			if err := sleep(ctx, r.Delay); err != nil {
				return res, err
			}
		}
	}
	o.Println()
	return res, nil
}

func (r *Runner) withRetry(ctx context.Context, o *out.Writer, it Item) error {
	for {
		err := r.Action(ctx, it)
		var rl *RateLimitError
		if !errors.As(err, &rl) {
			return err
		}
		wait := max(time.Until(rl.Reset)+2*time.Second, 5*time.Second)
		o.Printf("\nrate limited, resuming in %s at %s\n",
			wait.Round(time.Second), time.Now().Add(wait).Format(time.TimeOnly))
		if err := sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (r *Runner) progress(o *out.Writer, done, total int, res Result) {
	line := fmt.Sprintf("\r[%d/%d] removed %d · already gone %d · failed %d",
		done, total, res.Removed, res.Gone, res.Failed)
	if r.Spent != nil {
		line += " · spent ≈ $" + Money(r.Spent())
	}
	o.Print(line + "  ")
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
