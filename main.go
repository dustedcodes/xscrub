// Command xscrub purges your posts, replies, reposts and likes from X.
//
// Scrub-a-dub-dub, all your X posts and likes down the tub.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is overwritten at build time via -ldflags "-X main.version=...".
var version = "dev"

const usage = `xscrub: scrub-a-dub-dub, all your X posts and likes down the tub.

Purge your posts, replies, reposts and likes from X, using the list of
everything you ever did from your X data archive.

Usage:
  xscrub estimate -archive <zip|dir> [flags]              compare cost and time of each mode
  xscrub purge    -archive <zip|dir> -mode api|web [flags]  delete posts, replies and reposts
  xscrub unlike   -archive <zip|dir> -mode api|web [flags]  remove likes
  xscrub login    -client-id <id>                           sign in to the X API (OAuth 2.0)
  xscrub logout                                             revoke and delete the saved token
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
		fmt.Fprintln(os.Stderr, "xscrub:", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return nil
	}
	switch args[0] {
	case "estimate":
		return cmdEstimate(args[1:], stdout, stderr)
	case "purge":
		return cmdPurge(args[1:], stdin, stdout, stderr)
	case "unlike":
		return cmdUnlike(args[1:], stdin, stdout, stderr)
	case "login":
		return cmdLogin(args[1:], stdout, stderr)
	case "logout":
		return cmdLogout(args[1:], stdout, stderr)
	case "version", "-version", "--version":
		fmt.Fprintln(stdout, version)
		return nil
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	default:
		fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
}
