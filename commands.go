package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dustedcodes/xscrub/internal/archive"
	"github.com/dustedcodes/xscrub/internal/out"
	"github.com/dustedcodes/xscrub/internal/purge"
	"github.com/dustedcodes/xscrub/internal/state"
	"github.com/dustedcodes/xscrub/internal/userlist"
	"github.com/dustedcodes/xscrub/internal/xapi"
	"github.com/dustedcodes/xscrub/internal/xweb"
)

// options holds the flags shared by every command.
type options struct {
	archive   string
	users     string
	statePath string
	delay     time.Duration
	pricing   purge.Pricing
}

// register adds the flags every command has. Commands add -archive and
// -users themselves, depending on what they read.
func (o *options) register(fs *flag.FlagSet) {
	o.pricing = purge.DefaultPricing
	fs.StringVar(&o.statePath, "state", "xscrub-state.jsonl", "progress file; items recorded here are skipped")
	fs.DurationVar(&o.delay, "delay", purge.DefaultWebLimits.Delay, "web mode: pause between items")
	fs.Float64Var(&o.pricing.PerDelete, "price-delete", o.pricing.PerDelete, "api mode: USD per delete or unlike")
	fs.Float64Var(&o.pricing.PerLike, "price-like", o.pricing.PerLike, "api mode: USD per like (for -relike)")
	fs.Float64Var(&o.pricing.PerUserRead, "price-user-read", o.pricing.PerUserRead, "api mode: USD per user lookup")
	fs.IntVar(&o.pricing.RequestsPerWindow, "rate", o.pricing.RequestsPerWindow, "api mode: requests allowed per 15 minutes")
}

// webLimits returns the web-mode pacing for estimates, with the -delay flag.
func (o *options) webLimits() purge.WebLimits {
	l := purge.DefaultWebLimits
	l.Delay = o.delay
	return l
}

func (o *options) registerArchive(fs *flag.FlagSet) {
	fs.StringVar(&o.archive, "archive", "", "path to your X archive (.zip or extracted folder)")
}

func (o *options) registerUsers(fs *flag.FlagSet) {
	fs.StringVar(&o.users, "users", "", "text file of accounts to unfollow, one @handle, profile URL or id:<user ID> per line")
}

const errNoArchive = "-archive is required (request yours on x.com: Settings > Your account > Download an archive of your data)"

// load reads the archive and the list of items already done.
func (o *options) load() (*archive.Archive, map[string]bool, error) {
	if o.archive == "" {
		return nil, nil, errors.New(errNoArchive)
	}
	done, err := state.Read(o.statePath)
	if err != nil {
		return nil, nil, err
	}
	a, err := archive.Open(o.archive)
	if err != nil {
		return nil, nil, err
	}
	return a, done, nil
}

// loadUsers reads the user list and the list of items already done.
func (o *options) loadUsers() ([]purge.Item, map[string]bool, error) {
	if o.users == "" {
		return nil, nil, errors.New("-users is required: a text file with one account to unfollow per line")
	}
	done, err := state.Read(o.statePath)
	if err != nil {
		return nil, nil, err
	}
	users, err := userlist.Open(o.users)
	if err != nil {
		return nil, nil, err
	}
	return purge.Follows(users), done, nil
}

// handleLookups counts the follows given by handle, which api mode must look
// up to find their user IDs.
func handleLookups(items []purge.Item) int {
	n := 0
	for _, it := range items {
		if it.User.ID == "" {
			n++
		}
	}
	return n
}

func isDone(done map[string]bool) func(string) bool {
	return func(k string) bool { return done[k] }
}

func cmdEstimate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("estimate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	o.register(fs)
	o.registerArchive(fs)
	o.registerUsers(fs)
	only := fs.String("only", "all", "posts to include: comma-separated posts, replies, reposts, or all")
	relikeFlag := fs.String("relike", string(purge.RelikeAuto), "stale-like workaround to estimate: auto, always or never")
	mode := fs.String("mode", "both", "mode to estimate: api, web or both")
	if err := fs.Parse(args); err != nil {
		return err
	}
	kinds, err := purge.ParseKinds(*only)
	if err != nil {
		return err
	}
	relike, err := purge.ParseRelike(*relikeFlag)
	if err != nil {
		return err
	}
	if *mode != "api" && *mode != "web" && *mode != "both" {
		return fmt.Errorf("unknown -mode %q (use api, web or both)", *mode)
	}

	if o.archive == "" && o.users == "" {
		return errors.New(errNoArchive + "; or pass -users to estimate unfollowing")
	}

	p := out.New(stdout)
	pick := func(api, web purge.Estimate) []purge.Estimate {
		switch *mode {
		case "api":
			return []purge.Estimate{api}
		case "web":
			return []purge.Estimate{web}
		}
		return []purge.Estimate{api, web}
	}

	var done map[string]bool
	var a *archive.Archive
	var follows []purge.Item
	if o.archive != "" {
		if a, done, err = o.load(); err != nil {
			return err
		}
	}
	if o.users != "" {
		if follows, done, err = o.loadUsers(); err != nil {
			return err
		}
		follows = purge.Select(follows, nil, isDone(done), 0)
	}
	if len(done) > 0 {
		p.Printf("Skipping %d items already removed (from %s).\n\n", len(done), o.statePath)
	}

	if a != nil {
		if err = estimateArchive(p, a, kinds, relike, done, pick, o); err != nil {
			return err
		}
	}
	if o.users != "" {
		if a != nil {
			p.Println()
		}
		p.Println("Follows (xscrub unfollow):")
		if err = purge.PrintCounts(p, follows, []purge.Kind{purge.KindFollow}); err != nil {
			return err
		}
		p.Println()
		if err = purge.PrintEstimates(p, pick(
			purge.EstimateFollowsAPI(len(follows), handleLookups(follows), o.pricing),
			purge.EstimateFollowsWeb(len(follows), o.webLimits()))...); err != nil {
			return err
		}
	}

	p.Println("\nAPI prices are X's pay-per-use list prices; check docs.x.com before you run.")
	return p.Err()
}

// estimateArchive prints the posts and likes sections of "xscrub estimate".
func estimateArchive(p *out.Writer, a *archive.Archive, kinds map[purge.Kind]bool, relike purge.Relike,
	done map[string]bool, pick func(api, web purge.Estimate) []purge.Estimate, o options,
) error {
	posts := purge.Select(purge.Posts(a), kinds, isDone(done), 0)
	likes := purge.Select(purge.Likes(a), nil, isDone(done), 0)

	p.Println("Posts (xscrub purge):")
	if err := purge.PrintCounts(p, posts, purge.PostKinds); err != nil {
		return err
	}
	p.Println()
	if err := purge.PrintEstimates(p, pick(
		purge.EstimatePostsAPI(len(posts), o.pricing),
		purge.EstimatePostsWeb(len(posts), o.webLimits()))...); err != nil {
		return err
	}

	p.Printf("\nLikes (xscrub unlike -relike %s):\n", relike)
	if err := purge.PrintCounts(p, likes, []purge.Kind{purge.KindLike}); err != nil {
		return err
	}
	p.Println()
	if err := purge.PrintEstimates(p, pick(
		purge.EstimateLikesAPI(len(likes), relike, o.pricing),
		purge.EstimateLikesWeb(len(likes), relike, o.webLimits()))...); err != nil {
		return err
	}
	return p.Err()
}

// runFlags are the flags of the commands that remove things.
type runFlags struct {
	mode   string
	limit  int
	dryRun bool
	yes    bool
}

func (r *runFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&r.mode, "mode", "", "api (official, paid) or web (free, browser session)")
	fs.IntVar(&r.limit, "limit", 0, "process at most this many items (try a handful first)")
	fs.BoolVar(&r.dryRun, "dry-run", false, "list what would be removed without contacting X")
	fs.BoolVar(&r.yes, "yes", false, "skip the confirmation prompt")
}

func (r *runFlags) validate() error {
	if r.mode != "api" && r.mode != "web" {
		return errors.New(`-mode must be api or web (see "xscrub estimate" to compare them)`)
	}
	return nil
}

func cmdPurge(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("purge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	var r runFlags
	o.register(fs)
	o.registerArchive(fs)
	r.register(fs)
	only := fs.String("only", "all", "what to delete: comma-separated posts, replies, reposts, or all")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := r.validate(); err != nil {
		return err
	}
	kinds, err := purge.ParseKinds(*only)
	if err != nil {
		return err
	}
	a, done, err := o.load()
	if err != nil {
		return err
	}
	items := purge.Select(purge.Posts(a), kinds, isDone(done), r.limit)

	est := purge.EstimatePostsWeb(len(items), o.webLimits())
	if r.mode == "api" {
		est = purge.EstimatePostsAPI(len(items), o.pricing)
	}
	return execute(job{
		opts:   o,
		run:    r,
		verb:   "delete",
		items:  items,
		kinds:  purge.PostKinds,
		est:    est,
		webOps: []string{xweb.OpDeleteTweet},
		action: func(c client) purge.Action {
			return func(ctx context.Context, it purge.Item) error { return c.DeletePost(ctx, it.ID) }
		},
	}, stdin, stdout, stderr)
}

func cmdUnlike(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("unlike", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	var r runFlags
	o.register(fs)
	o.registerArchive(fs)
	r.register(fs)
	relikeFlag := fs.String("relike", string(purge.RelikeAuto),
		"stale likes that X won't unlike directly: auto (like again and unlike when X says the post isn't liked), always, or never")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := r.validate(); err != nil {
		return err
	}
	relike, err := purge.ParseRelike(*relikeFlag)
	if err != nil {
		return err
	}
	a, done, err := o.load()
	if err != nil {
		return err
	}
	items := purge.Select(purge.Likes(a), nil, isDone(done), r.limit)

	est := purge.EstimateLikesWeb(len(items), relike, o.webLimits())
	if r.mode == "api" {
		est = purge.EstimateLikesAPI(len(items), relike, o.pricing)
	}

	var notes []string
	if relike != purge.RelikeNever {
		notes = append(notes, "Re-liking a stale like briefly likes the post again, which can notify its author.")
	}
	if relike == purge.RelikeAuto && r.mode == "api" {
		notes = append(notes, "The X API reports every unlike as successful, so auto can't detect stale likes in api mode.\n"+
			"If likes remain afterwards, rerun with -relike always and a new -state file.")
	}

	webOps := []string{xweb.OpUnfavoriteTweet}
	if relike != purge.RelikeNever {
		webOps = append(webOps, xweb.OpFavoriteTweet)
	}
	return execute(job{
		opts:   o,
		run:    r,
		verb:   "unlike",
		items:  items,
		kinds:  []purge.Kind{purge.KindLike},
		est:    est,
		notes:  notes,
		webOps: webOps,
		action: func(c client) purge.Action {
			pause := o.delay
			if r.mode == "api" {
				pause = 0
			}
			return purge.Unliker(c, relike, pause)
		},
	}, stdin, stdout, stderr)
}

func cmdUnfollow(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("unfollow", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	var r runFlags
	o.register(fs)
	o.registerUsers(fs)
	r.register(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := r.validate(); err != nil {
		return err
	}
	all, done, err := o.loadUsers()
	if err != nil {
		return err
	}
	items := purge.Select(all, nil, isDone(done), r.limit)

	est := purge.EstimateFollowsWeb(len(items), o.webLimits())
	var notes []string
	if r.mode == "api" {
		lookups := handleLookups(items)
		est = purge.EstimateFollowsAPI(len(items), lookups, o.pricing)
		if lookups > 0 {
			notes = append(notes, fmt.Sprintf("%d accounts are given by @handle; api mode looks each one up first (a paid user lookup).\n"+
				"Write them as id:<user ID> to skip the lookups.", lookups))
		}
	}
	return execute(job{
		opts:      o,
		run:       r,
		verb:      "unfollow",
		items:     items,
		kinds:     []purge.Kind{purge.KindFollow},
		est:       est,
		notes:     notes,
		apiScopes: []string{"follows.write"},
		action: func(c client) purge.Action {
			return func(ctx context.Context, it purge.Item) error { return c.Unfollow(ctx, it.User) }
		},
	}, stdin, stdout, stderr)
}

// client is what both modes can do.
type client interface {
	DeletePost(ctx context.Context, id string) error
	Like(ctx context.Context, id string) error
	Unlike(ctx context.Context, id string) error
	Unfollow(ctx context.Context, u userlist.User) error
}

var (
	_ client = (*xapi.Client)(nil)
	_ client = (*xweb.Client)(nil)
)

type job struct {
	opts   options
	run    runFlags
	verb   string
	items  []purge.Item
	kinds  []purge.Kind
	est    purge.Estimate
	notes  []string
	webOps []string // GraphQL operations needed in web mode
	// apiScopes are the OAuth 2.0 scopes needed in api mode beyond those
	// every xscrub token has had.
	apiScopes []string
	action    func(client) purge.Action
}

func execute(j job, stdin io.Reader, stdout, stderr io.Writer) error {
	p := out.New(stdout)
	if len(j.items) == 0 {
		p.Println("Nothing left to " + j.verb + ".")
		return p.Err()
	}
	if err := printPlan(p, j); err != nil {
		return err
	}
	if j.run.dryRun {
		for _, it := range j.items {
			p.Printf("%-6s  %-20s  %s\n", it.Kind, it.ID, preview(it.Text))
		}
		return p.Err()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Check credentials before asking for confirmation.
	c, spent, err := connect(ctx, j, p)
	if err != nil {
		return err
	}
	if !j.run.yes {
		if err = confirm(p, stdin, j); err != nil {
			return err
		}
	}

	res, runErr := runJob(ctx, j, c, spent, stderr)

	p.Printf("Removed %d, already gone %d, failed %d.", res.Removed, res.Gone, res.Failed)
	if spent != nil {
		p.Printf(" API spend ≈ $%s.", purge.Money(spent()))
	}
	p.Println()
	switch {
	case errors.Is(runErr, context.Canceled):
		p.Printf("Interrupted. Progress is saved in %s; run the same command to resume.\n", j.opts.statePath)
		return p.Err()
	case runErr != nil:
		return runErr
	case res.Failed > 0:
		p.Println("Run the same command again to retry the failed items.")
	}
	return p.Err()
}

// printPlan shows what is about to happen and what it costs.
func printPlan(p *out.Writer, j job) error {
	if err := purge.PrintCounts(p, j.items, j.kinds); err != nil {
		return err
	}
	p.Println()
	if err := purge.PrintEstimates(p, j.est); err != nil {
		return err
	}
	p.Println()
	for _, n := range j.notes {
		p.Println(n)
	}
	if len(j.notes) > 0 {
		p.Println()
	}
	return p.Err()
}

// connect builds the client for the chosen mode.
func connect(ctx context.Context, j job, p *out.Writer) (client, func() float64, error) {
	if j.run.mode == "api" {
		ac, err := newAPIClient(j.opts.pricing, p, j.apiScopes...)
		if err != nil {
			return nil, nil, err
		}
		return ac, ac.Spent, nil
	}
	wc, err := newWebClient(ctx, j.webOps)
	if err != nil {
		return nil, nil, err
	}
	return wc, nil, nil
}

// confirm asks the user to type the command's verb before anything changes.
func confirm(p *out.Writer, stdin io.Reader, j job) error {
	p.Printf("This permanently changes %d items on X. Type %q to continue: ", len(j.items), j.verb)
	if err := p.Err(); err != nil {
		return err
	}
	answer, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("reading confirmation: %w", err)
	}
	if strings.TrimSpace(answer) != j.verb {
		return errors.New("aborted")
	}
	return nil
}

// runJob runs the purge and makes sure the progress file is closed.
func runJob(ctx context.Context, j job, c client, spent func() float64, progress io.Writer) (res purge.Result, err error) {
	store, err := state.Open(j.opts.statePath)
	if err != nil {
		return res, err
	}
	defer func() {
		if cerr := store.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("closing progress file: %w", cerr))
		}
	}()

	delay := j.opts.delay
	if j.run.mode == "api" {
		delay = 0 // the API's rate limit does the pacing
	}
	runner := &purge.Runner{
		Action:                 j.action(c),
		State:                  store,
		Delay:                  delay,
		Out:                    progress,
		Spent:                  spent,
		MaxConsecutiveFailures: 10,
	}
	return runner.Run(ctx, j.items)
}

// Environment overrides for when x.com changes and discovery breaks.
var queryIDEnv = map[string]string{
	xweb.OpDeleteTweet:     "XSCRUB_QID_DELETE_TWEET",
	xweb.OpFavoriteTweet:   "XSCRUB_QID_FAVORITE_TWEET",
	xweb.OpUnfavoriteTweet: "XSCRUB_QID_UNFAVORITE_TWEET",
}

func newWebClient(ctx context.Context, ops []string) (*xweb.Client, error) {
	env, err := requireEnv("XSCRUB_AUTH_TOKEN", "XSCRUB_CT0")
	if err != nil {
		return nil, err
	}
	session := xweb.Session{AuthToken: env[0], CT0: env[1]}

	cfg := xweb.Config{Bearer: os.Getenv("XSCRUB_WEB_BEARER"), QueryIDs: map[string]string{}}
	for _, op := range ops {
		cfg.QueryIDs[op] = os.Getenv(queryIDEnv[op])
	}
	if len(cfg.Missing(ops...)) > 0 {
		found, err := xweb.Discover(ctx, &http.Client{Timeout: 30 * time.Second}, xweb.DefaultBaseURL, session, ops...)
		if err != nil {
			vars := []string{"XSCRUB_WEB_BEARER"}
			for _, op := range ops {
				vars = append(vars, queryIDEnv[op])
			}
			return nil, fmt.Errorf("reading x.com's web app config: %w\nset %s to work around it", err, strings.Join(vars, ", "))
		}
		if cfg.Bearer == "" {
			cfg.Bearer = found.Bearer
		}
		for _, op := range ops {
			if cfg.QueryIDs[op] == "" {
				cfg.QueryIDs[op] = found.QueryIDs[op]
			}
		}
	}
	return xweb.New(session, cfg), nil
}

func requireEnv(names ...string) ([]string, error) {
	vals := make([]string, len(names))
	var missing []string
	for i, n := range names {
		vals[i] = strings.TrimSpace(os.Getenv(n))
		if vals[i] == "" {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing environment variables: %s", strings.Join(missing, ", "))
	}
	return vals, nil
}

func preview(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 60 {
		return string(r[:59]) + "…"
	}
	return s
}
