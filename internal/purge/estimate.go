package purge

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/dustedcodes/xscrub/internal/out"
)

// Pricing describes the X API pay-per-use prices and rate limits that an
// estimate is based on. X can change these at any time, so every field can
// be overridden from the command line.
type Pricing struct {
	PerDelete         float64       // USD per "Interaction: Delete" (delete a post, undo a like, unfollow)
	PerLike           float64       // USD per like, needed to re-like stale likes
	PerUserRead       float64       // USD per user lookup (once for likes and follows, plus one per @handle to unfollow)
	RequestsPerWindow int           // requests allowed per window, per endpoint
	Window            time.Duration // rate-limit window
}

// DefaultPricing is based on docs.x.com/x-api/getting-started/pricing as of
// December 2026. The like price and the 50 per 15 minutes rate limit come
// from third-party reports and are not confirmed by X's docs.
var DefaultPricing = Pricing{
	PerDelete:         0.010,
	PerLike:           0.015,
	PerUserRead:       0.010,
	RequestsPerWindow: 50,
	Window:            15 * time.Minute,
}

// Estimate is the projected cost and duration of a run in one mode.
type Estimate struct {
	Mode     string
	Note     string
	Requests int
	CostUSD  float64
	Duration time.Duration
}

// EstimatePostsAPI estimates deleting n posts through the official X API.
func EstimatePostsAPI(n int, p Pricing) Estimate {
	return Estimate{
		Mode:     "api",
		Note:     p.note(),
		Requests: n,
		CostUSD:  float64(n) * p.PerDelete,
		Duration: p.wait(n),
	}
}

// EstimateLikesAPI estimates removing n likes through the official X API.
//
// In auto mode the API can't tell xscrub that a like is stale (unliking
// always reports success), so auto costs the same as never.
func EstimateLikesAPI(n int, mode Relike, p Pricing) Estimate {
	e := Estimate{Mode: "api", Note: p.note()}
	if n == 0 {
		return e
	}
	e.Requests = n + 1 // plus one lookup of your own user ID
	e.CostUSD = float64(n)*p.PerDelete + p.PerUserRead
	// Liking and unliking have separate rate limits, so re-likes run alongside.
	e.Duration = p.wait(n)
	if mode == RelikeAlways {
		e.Requests += n
		e.CostUSD += float64(n) * p.PerLike
		e.Note += fmt.Sprintf(", +$%.3f per re-like", p.PerLike)
	}
	return e
}

// EstimateFollowsAPI estimates unfollowing n accounts through the official
// X API, of which lookups are given as @handles and must first be looked up
// to find their user IDs.
func EstimateFollowsAPI(n, lookups int, p Pricing) Estimate {
	e := Estimate{Mode: "api", Note: p.note()}
	if n == 0 {
		return e
	}
	// Plus one lookup of your own user ID. Lookups have a much higher rate
	// limit than unfollows, so only the unfollows set the pace.
	e.Requests = n + lookups + 1
	e.CostUSD = float64(n)*p.PerDelete + float64(lookups+1)*p.PerUserRead
	e.Duration = p.wait(n)
	if lookups > 0 {
		e.Note += fmt.Sprintf(", +$%.3f per @handle lookup", p.PerUserRead)
	}
	return e
}

// WebLimits describes how fast the x.com web session gets through items.
// The zero value means no pause, no request time and no rate limit.
type WebLimits struct {
	Delay             time.Duration // pause between items (-delay)
	RequestTime       time.Duration // typical round trip of one request
	RequestsPerWindow int           // requests allowed per window, per operation; 0 means unlimited
	Window            time.Duration // rate-limit window
}

// DefaultWebLimits is based on real runs in December 2026: a request took
// about 0.4s, and x.com allowed 200 post deletions per 15 minutes before
// rate limiting. The same limit is assumed for liking, unliking and
// unfollowing, which each have their own counter.
var DefaultWebLimits = WebLimits{
	Delay:             time.Second,
	RequestTime:       400 * time.Millisecond,
	RequestsPerWindow: 200,
	Window:            15 * time.Minute,
}

// EstimatePostsWeb estimates deleting n posts through the x.com web session.
func EstimatePostsWeb(n int, l WebLimits) Estimate {
	return Estimate{
		Mode:     "web",
		Note:     l.note(),
		Requests: n,
		Duration: l.duration(n, l.Delay+l.RequestTime),
	}
}

// EstimateFollowsWeb estimates unfollowing n accounts through the x.com web
// session. x.com accepts handles directly, so there are no lookups.
func EstimateFollowsWeb(n int, l WebLimits) Estimate {
	return EstimatePostsWeb(n, l)
}

// EstimateLikesWeb estimates removing n likes through the x.com web session.
// In auto mode, each stale like adds two more requests, which can't be known
// in advance.
func EstimateLikesWeb(n int, mode Relike, l WebLimits) Estimate {
	e := EstimatePostsWeb(n, l)
	switch mode {
	case RelikeAlways:
		// Like, pause, unlike, pause. Liking and unliking are rate-limited
		// separately, so each still makes n requests against its own limit.
		e.Requests *= 2
		e.Duration = l.duration(n, 2*(l.Delay+l.RequestTime))
		e.Note += ", like + unlike each"
	case RelikeAuto:
		e.Note += ", more if likes are stale"
	}
	return e
}

func (p Pricing) note() string {
	return fmt.Sprintf("X pay-per-use, $%.3f per delete, %d per %s", p.PerDelete, p.RequestsPerWindow, short(p.Window))
}

func (l WebLimits) note() string {
	s := fmt.Sprintf("free, logged-in x.com session, %s between items", short(l.Delay))
	if l.RequestsPerWindow > 0 && l.Window > 0 {
		s += fmt.Sprintf(", %d per %s", l.RequestsPerWindow, short(l.Window))
	}
	return s
}

// duration estimates n items that each take perItem, where every operation
// may run at most RequestsPerWindow times per Window. Once a window's
// requests are used up, the run waits for the window to end.
func (l WebLimits) duration(n int, perItem time.Duration) time.Duration {
	if n <= 0 {
		return 0
	}
	if l.RequestsPerWindow <= 0 || l.Window <= 0 || n <= l.RequestsPerWindow {
		return time.Duration(n) * perItem
	}
	full := (n - 1) / l.RequestsPerWindow // windows that hit the limit
	rest := n - full*l.RequestsPerWindow
	window := max(time.Duration(l.RequestsPerWindow)*perItem, l.Window)
	return time.Duration(full)*window + time.Duration(rest)*perItem
}

func (p Pricing) wait(n int) time.Duration {
	if n == 0 || p.RequestsPerWindow <= 0 {
		return 0
	}
	return time.Duration((n-1)/p.RequestsPerWindow) * p.Window
}

// PrintCounts writes how many items of each kind there are.
func PrintCounts(w io.Writer, items []Item, kinds []Kind) error {
	c := map[Kind]int{}
	for _, it := range items {
		c[it.Kind]++
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	o := out.New(tw)
	for _, k := range kinds {
		o.Printf("  %s\t%8s\n", plural(k), thousands(c[k]))
	}
	if len(kinds) > 1 {
		o.Printf("  total\t%8s\n", thousands(len(items)))
	}
	return errors.Join(o.Err(), tw.Flush())
}

// PrintEstimates writes a cost and time table for the given estimates.
func PrintEstimates(w io.Writer, estimates ...Estimate) error {
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	o := out.New(tw)
	o.Println("  mode\tcost\ttime (approx.)\tbased on")
	for _, e := range estimates {
		o.Printf("  %s\t$%s\t%s\t%s\n", e.Mode, Money(e.CostUSD), Human(e.Duration), e.Note)
	}
	return errors.Join(o.Err(), tw.Flush())
}

// Human formats a duration as "3h 05m", "12m" or "<1m".
func Human(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// Money formats USD as "1,234.50".
func Money(v float64) string {
	cents := int64(v*100 + 0.5)
	return thousands64(cents/100) + fmt.Sprintf(".%02d", cents%100)
}

// short formats 15m0s as 15m and 1h0m0s as 1h.
func short(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func plural(k Kind) string {
	if k == KindReply {
		return "replies"
	}
	return string(k) + "s"
}

func thousands(n int) string { return thousands64(int64(n)) }

func thousands64(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
