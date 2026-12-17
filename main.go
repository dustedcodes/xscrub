// Command xscrub purges your posts, replies, reposts and likes from X, and
// unfollows the accounts you list.
//
// Scrub-a-dub-dub, all your X posts and likes down the tub.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/dustedcodes/xscrub/internal/out"
)

// version is overwritten at build time via -ldflags "-X main.version=...".
var version = "dev"

const usage = `xscrub: scrub-a-dub-dub, all your X posts and likes down the tub.

Purge your posts, replies, reposts and likes from X, using the list of
everything you ever did from your X data archive, and unfollow accounts
listed in a text file (one @handle, profile URL or id:<user ID> per line).

Usage:
  xscrub estimate -archive <zip|dir> [-users <file>] [flags]  compare cost and time of each mode
  xscrub purge    -archive <zip|dir> -mode api|web [flags]    delete posts, replies and reposts
  xscrub unlike   -archive <zip|dir> -mode api|web [flags]    remove likes
  xscrub unfollow -users <file> -mode api|web [flags]         unfollow the accounts listed in a text file
  xscrub login    -client-id <id>                             sign in to the X API (OAuth 2.0)
  xscrub logout                                               revoke and delete the saved token
  xscrub version

Modes:
  api   Official X API, pay-per-use (about $0.01 per item). Needs a developer
        account with credits. Sign in once with "xscrub login", or set
        OAuth 1.0a keys: XSCRUB_API_KEY, XSCRUB_API_SECRET,
        XSCRUB_ACCESS_TOKEN, XSCRUB_ACCESS_SECRET
  web   Free. Uses your logged-in x.com browser session. Not an official API,
        and automating it may break X's Terms of Service. Needs:
          XSCRUB_AUTH_TOKEN, XSCRUB_CT0   (cookies from x.com)

Run "xscrub <command> -h" for the flags of a command.
`

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		// If stderr itself is broken there is nowhere left to report that.
		out.New(os.Stderr).Println("xscrub:", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return printUsage(stderr)
	}
	switch args[0] {
	case "estimate":
		return cmdEstimate(args[1:], stdout, stderr)
	case "purge":
		return cmdPurge(args[1:], stdin, stdout, stderr)
	case "unlike":
		return cmdUnlike(args[1:], stdin, stdout, stderr)
	case "unfollow":
		return cmdUnfollow(args[1:], stdin, stdout, stderr)
	case "login":
		return cmdLogin(args[1:], stdout, stderr)
	case "logout":
		return cmdLogout(args[1:], stdout, stderr)
	case "version", "-version", "--version":
		p := out.New(stdout)
		p.Println(version)
		return p.Err()
	case "help", "-h", "-help", "--help":
		return printUsage(stdout)
	default:
		if err := printUsage(stderr); err != nil {
			return err
		}
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printUsage(w io.Writer) error {
	p := out.New(w)
	p.Print(usage)
	return p.Err()
}
