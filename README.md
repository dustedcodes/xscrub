![xscrub — Go Gopher scrubbing an X timeline clean](assets/banner.jpg)

# xscrub

[![CI](https://github.com/dustedcodes/xscrub/actions/workflows/build.yml/badge.svg)](https://github.com/dustedcodes/xscrub/actions/workflows/build.yml)

> **Scrub-a-dub-dub, all your X posts and likes down the tub.**

`xscrub` is a small command-line tool that scrubs your X (formerly Twitter) history: your posts, replies, reposts and likes. It works from your X data archive, so it reaches everything you've ever posted, not just the last few thousand items the X timeline still shows. It can also unfollow a list of accounts that you give it in a text file.

> [!WARNING]
> `xscrub` is in early development. Deleting posts, replies and reposts in web mode (`xscrub purge -mode web`) has been tested end to end against the real X; removing likes (`xscrub unlike`), unfollowing (`xscrub unfollow`) and api mode have not been tested much yet. **Deleting is permanent.** Always start with `-dry-run` and then `-limit 5`.

---

## Contents

1. [How it works](#how-it-works)
2. [Step 1: Request your X archive](#step-1-request-your-x-archive)
3. [Step 2: Install xscrub](#step-2-install-xscrub)
4. [Step 3: Choose a mode (free or paid)](#step-3-choose-a-mode-free-or-paid)
5. [Step 4a: Set up web mode (free)](#step-4a-set-up-web-mode-free)
6. [Step 4b: Set up api mode (paid)](#step-4b-set-up-api-mode-paid)
7. [Step 5: Check what will be removed and what it costs](#step-5-check-what-will-be-removed-and-what-it-costs)
8. [Step 6: Delete your posts](#step-6-delete-your-posts)
9. [Step 7: Remove your likes](#step-7-remove-your-likes)
10. [Step 8: Unfollow accounts](#step-8-unfollow-accounts)
11. [Step 9: Check the result and clean up](#step-9-check-the-result-and-clean-up)
12. [Reference](#reference)
13. [Troubleshooting](#troubleshooting)
14. [Disclaimer](#disclaimer)
15. [Development](#development)

---

## How it works

```
 your X archive (.zip)  ──►  xscrub  ──►  X deletes posts and removes likes
  lists every post and like    │
                               └─ saves its progress to xscrub-state.jsonl, so it can stop and resume
```

1. You download your archive from X. It lists the ID of every post, reply, repost and like you've ever made.
2. `xscrub` reads that list and asks X to remove each item, one at a time.
3. It records everything it has finished. If it's interrupted or rate-limited, running the same command again picks up where it stopped.

There are three commands that remove things:

| Command | Removes |
|---|---|
| `xscrub purge` | your posts, replies and reposts (from your archive) |
| `xscrub unlike` | your likes (from your archive) |
| `xscrub unfollow` | follows of the accounts listed in a text file (see [Step 8](#step-8-unfollow-accounts)) |

---

## Step 1: Request your X archive

Do this first, because **X can take a day or more** to prepare the archive.

1. Log in at [x.com](https://x.com).
2. Go to **More → Settings and privacy → Your account → Download an archive of your data**.
3. Confirm your password and the verification code X sends you.
4. Click **Request archive**.
5. Wait for X's email or in-app notification, then download the `.zip` file. Download it promptly, because the link expires after a few days.

**Keep this zip somewhere safe.** It's your only copy of your history once `xscrub` has run. You don't need to unzip it; `xscrub` reads the zip directly.

> Anything you post or like *after* requesting the archive isn't in it. Request the archive when you're ready to stop using the account, or request a fresh one later and run `xscrub` again.

---

## Step 2: Install xscrub

You need **Go 1.27 or newer**.

1. Install Go from [go.dev/dl](https://go.dev/dl/) (or run `brew install go` on macOS).
2. Install `xscrub`:

   ```sh
   go install github.com/dustedcodes/xscrub@latest
   ```

3. Check that it works:

   ```sh
   xscrub version
   ```

   If you see `command not found`, add Go's bin folder to your `PATH`. On macOS or Linux, run `export PATH="$PATH:$(go env GOPATH)/bin"`; on Windows, the installer usually adds it for you.

**From source:** run `git clone https://github.com/dustedcodes/xscrub && cd xscrub && go build` to get a `./xscrub` binary.

---

## Step 3: Choose a mode (free or paid)

`xscrub` can talk to X in two ways. You pick one each time you run it with `-mode web` or `-mode api`.

| | **web** mode | **api** mode |
|---|---|---|
| **Cost** | Free | About **$0.01 per post or like** with X's pay-per-use API |
| **What you need** | To be logged in to x.com in a browser | An X developer account with prepaid credits, and a one-time `xscrub login` |
| **How it works** | Sends the same requests x.com makes when you click *Delete* or *Unlike* | X's official, documented API |
| **Speed** | About 200 items per 15 minutes (x.com's rate limit) | About 50 items per 15 minutes (X's rate limit) |
| **Risk** | Not an official API. It may break X's Terms of Service, and X can lock accounts it thinks are automated. It can also stop working when X changes its website. | Fully sanctioned by X, but it costs money |

**Example:** 1,000 posts and 2,500 likes cost $0 in web mode and about $35 in api mode. Step 5 shows you the exact figures for your own archive.

**Most people should use web mode.** It works with any account, including free and X Premium accounts, at no extra cost. Use api mode if you want to stay within X's rules and don't mind paying.

---

## Step 4a: Set up web mode (free)

`xscrub` needs two cookies from your logged-in browser session: `auth_token` and `ct0`.

1. Open [x.com](https://x.com) in Chrome, Edge, Brave or Firefox and make sure you're logged in.
2. Open the developer tools: press **F12**, or **Cmd + Option + I** on a Mac.
3. Find the cookies:
   - **Chrome, Edge or Brave:** go to the **Application** tab → **Storage** → **Cookies** → `https://x.com`
   - **Firefox:** go to the **Storage** tab → **Cookies** → `https://x.com`
4. Copy the **Value** of the cookie named `auth_token`, then of the cookie named `ct0`.
5. In the terminal where you'll run `xscrub`, set them as environment variables.

   **macOS or Linux.** `read -s` keeps the values out of your shell history. Paste each value and press Enter:

   ```sh
   read -rs XSCRUB_AUTH_TOKEN && export XSCRUB_AUTH_TOKEN
   read -rs XSCRUB_CT0 && export XSCRUB_CT0
   ```

   **Windows (PowerShell):**

   ```powershell
   $env:XSCRUB_AUTH_TOKEN = "paste auth_token here"
   $env:XSCRUB_CT0        = "paste ct0 here"
   ```

> [!CAUTION]
> These cookies give **full access to your X account**. Never share them, commit them or paste them anywhere else. When you're done, log out of x.com in that browser; this makes the cookies stop working.

These variables last only as long as the terminal window. If you open a new window, set them again.

**Optional: keep them in a file for long runs.** Removing tens of thousands of likes can take most of a day, across several terminal windows. With [direnv](https://direnv.net/), create a file named `.envrc` in the folder you run `xscrub` from and paste the values between the quotes:

```sh
export XSCRUB_AUTH_TOKEN=''
export XSCRUB_CT0=''
```

Then make it readable only by you and load it:

```sh
chmod 600 .envrc
direnv allow
```

Without direnv, run `source .envrc` in each new terminal window instead. Never put this file in a git repository or a synced folder, and clear the values when you're done.

---

## Step 4b: Set up api mode (paid)

Skip this step if you're using web mode.

You'll create an X developer app, add credits to it, and sign in once with `xscrub login`. This uses **OAuth 2.0**: `xscrub` opens X in your browser, you click **Authorize app**, and that's it. You never copy or paste tokens.

### 1. Create a developer account and app

1. Go to the X developer console at [console.x.com](https://console.x.com) (or [developer.x.com](https://developer.x.com)) and sign in **with the X account you want to clean up**.
2. Accept the Developer Agreement and Policy.
3. Create a **new app**. The name and description can be anything, for example "Personal cleanup".

### 2. Add credits

1. In the console, open **Billing** (it may be labelled *Credits* or *Usage*).
2. Add a payment card and buy enough credits for your run. Step 5 shows how much you need.
3. **Optional but recommended:** set a spending limit and turn off auto-recharge, so a mistake can't cost more than you planned.

### 3. Turn on OAuth 2.0 for the app

1. Open your app → **User authentication settings** → **Set up** (or **Edit**).
2. **App permissions:** choose **Read and write**.
3. **Type of App:** choose **Native App**. This is the right type for a command-line tool and means you won't need a client secret.
4. **Callback URI / Redirect URL:** enter exactly

   ```
   http://127.0.0.1:8765/callback
   ```

5. **Website URL:** X requires one; `https://github.com/dustedcodes/xscrub` or any site of yours is fine.
6. Save.
7. Open **Keys and tokens** and copy the **OAuth 2.0 Client ID**. It isn't secret, but you'll need it in the next step.

### 4. Sign in

```sh
xscrub login -client-id YOUR_CLIENT_ID
```

Your browser opens X's consent page. Check that it shows the account you want to clean up, then click **Authorize app**. The page then says *"xscrub is authorized"*, and the terminal confirms that you're logged in.

- `xscrub` asks X for permission to read your account, delete posts, like and unlike posts, and unfollow accounts. It also asks for *offline access*, which lets it renew its sign-in for runs longer than two hours.
- If you signed in with an older version of `xscrub`, which didn't ask for permission to unfollow, `xscrub unfollow` tells you to run `xscrub login` again.
- The token is saved in your user config folder, readable only by you:
  - macOS: `~/Library/Application Support/xscrub/`
  - Linux: `~/.config/xscrub/`
  - Windows: `%AppData%\xscrub\`

  Set `XSCRUB_TOKEN_FILE` to store it somewhere else.
- If the browser doesn't open, for example on a remote machine, use `xscrub login -client-id YOUR_CLIENT_ID -no-browser` and open the printed link yourself. The link has to be opened on the **same computer** that runs `xscrub`, because X sends you back to `127.0.0.1`.
- If port 8765 is already in use, pick another port, for example `-redirect http://127.0.0.1:9876/callback`, and register that exact URL in your app.
- If you chose **Web App** instead of Native App in step 3, also set `XSCRUB_CLIENT_SECRET` to the app's OAuth 2.0 client secret before you run `xscrub login`.

From now on, every `-mode api` command uses this sign-in automatically.

### Alternative: OAuth 1.0a keys

If your app still offers **OAuth 1.0a** keys, you can use those instead of `xscrub login`. X has said it's phasing them out, so prefer OAuth 2.0 if you can.

1. In **User authentication settings**, set **App permissions** to **Read and write** *before* you generate any keys.
2. In **Keys and tokens**, generate the **API Key and Secret** and an **Access Token and Secret**.
3. Set them in your terminal:

   ```sh
   read -rs XSCRUB_API_KEY && export XSCRUB_API_KEY
   read -rs XSCRUB_API_SECRET && export XSCRUB_API_SECRET
   read -rs XSCRUB_ACCESS_TOKEN && export XSCRUB_ACCESS_TOKEN
   read -rs XSCRUB_ACCESS_SECRET && export XSCRUB_ACCESS_SECRET
   ```

`xscrub` uses the `xscrub login` token if there is one, and otherwise falls back to these keys.

> [!IMPORTANT]
> An OAuth 1.0a Access Token created while the app was read-only **stays read-only**, and every delete fails with HTTP 403. If that happens, regenerate the Access Token and Secret.

---

## Step 5: Check what will be removed and what it costs

Point `xscrub` at your archive zip. Use your own file name:

```sh
xscrub estimate -archive ~/Downloads/twitter-2026-12-14.zip
```

```
Posts (xscrub purge):
  posts         533
  replies       267
  reposts       200
  total       1,000

  mode   cost     time (approx.)   based on
  api    $10.00   4h 45m           X pay-per-use, $0.010 per delete, 50 per 15m
  web    $0.00    1h 04m           free, logged-in x.com session, 1s between items, 200 per 15m

Likes (xscrub unlike -relike auto):
  likes     2,500

  mode   cost     time (approx.)   based on
  api    $25.01   12h 15m          X pay-per-use, $0.010 per delete, 50 per 15m
  web    $0.00    3h 02m           free, logged-in x.com session, 1s between items, 200 per 15m, more if likes are stale
```

This step doesn't contact X and needs no login.

X's prices can change. Check the [current price list](https://docs.x.com/x-api/getting-started/pricing). If the prices differ, pass the new ones with `-price-delete`, `-price-like` or `-price-user-read`.

---

## Step 6: Delete your posts

Run these from a folder you'll come back to. `xscrub` saves its progress file, `xscrub-state.jsonl`, in the current folder.

**1. Preview.** This lists everything that would be deleted, without contacting X:

```sh
xscrub purge -archive ~/Downloads/twitter-2026-12-14.zip -mode web -dry-run
```

**2. Try five posts:**

```sh
xscrub purge -archive ~/Downloads/twitter-2026-12-14.zip -mode web -limit 5
```

`xscrub` shows the estimate and asks you to type `delete` to confirm. When it finishes, check your profile on x.com to see that those posts are gone.

**3. Run it in full:**

```sh
xscrub purge -archive ~/Downloads/twitter-2026-12-14.zip -mode web
```

A progress line shows how far it has got. It's safe to:

- **press Ctrl+C at any time.** Run the same command again to resume.
- **leave it running through rate limits.** It waits until X allows more requests and then carries on by itself.
- **run it again afterwards.** Items it already finished are skipped, and items that failed are retried.

To delete only some kinds of posts, use `-only`, for example `-only reposts` or `-only posts,replies`.

For api mode, use `-mode api` instead of `-mode web` in each command.

---

## Step 7: Remove your likes

Follow the same pattern with `unlike`:

```sh
xscrub unlike -archive ~/Downloads/twitter-2026-12-14.zip -mode web -dry-run
xscrub unlike -archive ~/Downloads/twitter-2026-12-14.zip -mode web -limit 5
xscrub unlike -archive ~/Downloads/twitter-2026-12-14.zip -mode web
```

Type `unlike` when asked to confirm.

### Stale likes and `-relike`

X has a long-standing quirk with old likes: they still appear in your archive and your like count, but X no longer treats them as liked, so a plain unlike does nothing. The fix is to **like the post again, then unlike it**. `xscrub` does this for you:

| `-relike` | What it does | Use it when |
|---|---|---|
| `auto` (default) | Unlikes the post. If X says it isn't liked, likes it again and then unlikes it. | Most runs |
| `always` | Likes and then unlikes every post | Your like count is still above zero after an `auto` run, or you're in api mode (see below) |
| `never` | Only unlikes | You don't want any post liked again, even briefly |

> Re-liking briefly likes the post again, which **can send its author a notification**.

**In api mode,** X reports every unlike as successful, even for stale likes, so `auto` can't spot them. If your like count hasn't dropped to zero afterwards, run a second pass with a new progress file:

```sh
xscrub unlike -archive ~/Downloads/twitter-2026-12-14.zip -mode api -relike always -state likes-pass2.jsonl
```

The same second pass works in web mode if anything is left after an `auto` run.

---

## Step 8: Unfollow accounts

`xscrub unfollow` unfollows the accounts listed in a plain text file. It doesn't need your archive. Write one account per line, in any of these forms:

```text
# Lines starting with # are comments, and blank lines are ignored.
@jack
nasa                              # a handle without the @ works too
https://x.com/someone             # a profile URL (x.com or twitter.com)
https://x.com/i/user/783214       # a profile URL by user ID
id:783214                         # a numeric user ID
```

A bare number such as `12345` is rejected, because it could be either a handle or a user ID. Write `@12345` for a handle or `id:12345` for an ID. Handles are not case-sensitive, and duplicates are skipped.

Then follow the same pattern as before:

```sh
xscrub unfollow -users unfollow.txt -mode web -dry-run
xscrub unfollow -users unfollow.txt -mode web -limit 5
xscrub unfollow -users unfollow.txt -mode web
```

Type `unfollow` when asked to confirm. X doesn't notify the people you unfollow.

- Accounts that no longer exist or are suspended are counted as *already gone*. Unfollowing an account you don't follow also counts as success.
- To see the cost first, run `xscrub estimate -users unfollow.txt`. You can add `-archive` to include your posts and likes in the same estimate.
- **In api mode,** X needs each account's numeric user ID, so `xscrub` looks up every `@handle` first. This is a paid user lookup, so an unfollow by handle costs about twice as much as one by `id:`. Web mode takes handles directly and is free.
- The pay-per-use price of an unfollow, and the rate limit of about 50 per 15 minutes, are assumed to match deleting a post. Check X's price list.

---

## Step 9: Check the result and clean up

1. Open your profile on x.com and check the **Posts**, **Replies** and **Likes** tabs, and your **Following** list. The post and like counts can take a while to update.
2. If something is still there:
   - Run the same command again; failed items are retried.
   - For likes, try `-relike always` with a new `-state` file, as described in Step 7.
   - For follows, check that the accounts in your list are written correctly. If an account has changed its handle since you wrote the list, its old handle no longer finds it; use its new handle or its `id:` instead.
   - Anything posted or liked after you requested the archive isn't in it. Remove those items by hand, or request a new archive.
3. Clean up your credentials:
   - **Web mode:** log out of x.com in the browser you copied the cookies from.
   - **API mode:** run `xscrub logout`, which revokes the sign-in and deletes the saved token, then delete the app in the developer console.
   - Close the terminal, which clears the environment variables. If you kept them in an `.envrc` file, delete it or clear the values.
4. You can delete `xscrub-state.jsonl` once you're happy with the result. **Keep your archive zip** if you want a record of what you posted.

---

## Reference

### Commands

```
xscrub estimate -archive <zip|folder> [-users <file>] [flags]  compare cost and time of each mode
xscrub purge    -archive <zip|folder> -mode api|web [flags]    delete posts, replies and reposts
xscrub unlike   -archive <zip|folder> -mode api|web [flags]    remove likes
xscrub unfollow -users <file> -mode api|web [flags]            unfollow the accounts listed in a text file
xscrub login    -client-id <id> [-redirect <url>] [-no-browser]  sign in to the X API (OAuth 2.0)
xscrub logout                                                  revoke the sign-in and delete the saved token
xscrub version
```

Run `xscrub <command> -h` to see every flag.

### Common flags

| Flag | Default | Meaning |
|---|---|---|
| `-archive` | none | Your X archive, as the `.zip` or an extracted folder. Required for `purge` and `unlike` |
| `-users` | none | `unfollow` and `estimate`: text file of accounts to unfollow, one per line (see [Step 8](#step-8-unfollow-accounts)) |
| `-mode` | none | `web` (free) or `api` (paid). Required for `purge`, `unlike` and `unfollow` |
| `-dry-run` | off | List what would be removed without contacting X |
| `-limit N` | 0 (no limit) | Stop after N items |
| `-yes` | off | Skip the confirmation prompt |
| `-state` | `xscrub-state.jsonl` | Progress file; items listed in it are skipped |
| `-delay` | `1s` | Web mode: pause between items. Raising it spreads the requests out but doesn't make the run faster, because x.com allows about 200 per 15 minutes either way |
| `-only` | `all` | `purge` and `estimate`: any of `posts,replies,reposts` |
| `-relike` | `auto` | `unlike` and `estimate`: `auto`, `always` or `never` |
| `-price-delete`, `-price-like`, `-price-user-read`, `-rate` | X's current list prices | API mode: override prices and rate limits for estimates. Unfollows use `-price-delete`, and handle lookups use `-price-user-read` |

### Environment variables

| Variable | Mode | Value |
|---|---|---|
| `XSCRUB_AUTH_TOKEN` | web | the `auth_token` cookie from x.com |
| `XSCRUB_CT0` | web | the `ct0` cookie from x.com |
| `XSCRUB_CLIENT_ID` | api | OAuth 2.0 Client ID; you can use this instead of `xscrub login -client-id` |
| `XSCRUB_CLIENT_SECRET` | api | OAuth 2.0 client secret, only for "Web App" type apps |
| `XSCRUB_TOKEN_FILE` | api | where `xscrub login` saves its token (default: your user config folder) |
| `XSCRUB_API_KEY`, `XSCRUB_API_SECRET` | api | OAuth 1.0a alternative: the app's API Key and Secret |
| `XSCRUB_ACCESS_TOKEN`, `XSCRUB_ACCESS_SECRET` | api | OAuth 1.0a alternative: your account's Access Token and Secret |
| `XSCRUB_WEB_BEARER`, `XSCRUB_QID_DELETE_TWEET`, `XSCRUB_QID_FAVORITE_TWEET`, `XSCRUB_QID_UNFAVORITE_TWEET` | web | Optional manual overrides; see Troubleshooting |

---

## Troubleshooting

**"missing environment variables"**
: The variables from Step 4 aren't set in this terminal window. Set them again.

**"Operation not permitted" when reading the archive (macOS)**
: macOS stops apps from reading your Downloads, Desktop and Documents folders until you allow it. Either move the zip somewhere else, for example `~/xscrub/`, using Finder, or open **System Settings → Privacy & Security → Files and Folders** and allow your terminal app to access the folder, then quit and reopen the terminal.

**"x.com rejected the session (HTTP 401/403)"**
: Your cookies have expired, or you logged out. Copy fresh `auth_token` and `ct0` values (Step 4a) and run the command again; it resumes where it stopped.

**"reading x.com's web app config" / "query ID is probably outdated"**
: X changed its website. `xscrub` reads a few internal values from x.com at startup and couldn't find them. Check for a newer version (`go install github.com/dustedcodes/xscrub@latest`) or open an issue.

  If you're comfortable with your browser's developer tools, you can set the values yourself. On x.com, open the **Network** tab, delete a test post, and find the `DeleteTweet` request. Its URL looks like `/i/api/graphql/<QUERY_ID>/DeleteTweet`, and its `authorization` header is `Bearer <TOKEN>`. Set `XSCRUB_QID_DELETE_TWEET` and `XSCRUB_WEB_BEARER` to those values. Do the same with a like and an unlike for `XSCRUB_QID_FAVORITE_TWEET` and `XSCRUB_QID_UNFAVORITE_TWEET`.

**"unfollow.txt: line N: …"**
: A line in your `-users` file isn't a handle, profile URL or `id:` entry. The message names the line; see [Step 8](#step-8-unfollow-accounts) for the accepted forms.

**"your "xscrub login" token doesn't allow this"**
: You signed in before `xscrub` could unfollow. Run `xscrub login` again to grant the new permission.

**"X API refused the request (HTTP 403)"**
: Your app isn't set to *Read and write*. Fix the permissions, then run `xscrub login` again. With OAuth 1.0a keys, also regenerate the Access Token and Secret (Step 4b).

**"api mode needs credentials"**
: You haven't run `xscrub login` yet, or haven't set OAuth 1.0a keys. See Step 4b.

**The X consent page says the redirect URI / callback is invalid**
: The callback URL in your app settings must match exactly, including `http://`, `127.0.0.1`, the port and `/callback`. Fix it in **User authentication settings**, or pass the URL you registered with `-redirect`.

**"refreshing the X access token" / "token request failed"**
: The saved sign-in has expired or been revoked. Run `xscrub login` again; the next run resumes where it stopped.

**"X API says payment required (HTTP 402)"**
: You're out of credits. Top up in the developer console, then run the same command again.

**"rate limited, resuming in …"**
: This is normal. X limits how fast you can make changes, so `xscrub` waits and then carries on by itself. In web mode, x.com allows about 200 deletions per 15 minutes, so expect a pause of about 10 minutes after every 200 items. The estimate already includes these pauses. Raising `-delay`, for example to `-delay 5s`, spreads the requests out so you hit the limit less often, but the run takes about as long.

**My like count isn't zero**
: See [Stale likes and `-relike`](#stale-likes-and--relike). Also, X's counters can lag behind for a while.

**Reposts**
: Reposts are removed by deleting the repost's own ID from the archive.

**Not covered yet**
: DMs, bookmarks, followers and lists. Follows are only removed for accounts you list; xscrub doesn't read them from your archive.

---

## Disclaimer

Web mode automates x.com's website on your behalf. This may break X's Terms of Service, and X can rate-limit or lock accounts that do it. API mode costs real money, billed by X. Deletion is permanent. This software is provided as-is, without warranty; use it at your own risk.

## Development

```bash
./build.sh
```

This runs `go mod tidy` and `go mod verify`, then build, vet, tests with the race detector and coverage, the tests again in FIPS 140-only mode, the formatting check, `golangci-lint`, and `govulncheck` (when installed). Useful subcommands: `./build.sh fuzz` (fuzz smoke tests across all packages), `./build.sh cover` (per-function coverage), `./build.sh cross` (Linux/macOS/Windows compile check), `./build.sh fmt`, and `./build.sh hooks` (installs the Cocogitto commit-msg hook). It needs [golangci-lint](https://golangci-lint.run/) v2. Commits follow [Conventional Commits](https://www.conventionalcommits.org/), and releases are cut automatically from them.

To test against a real account from a clone of this repository, put your archive in `.archives/` and your web-mode cookies in `.envrc` (see Step 4a). Both are gitignored, as are progress files (`*.jsonl`), so personal data and credentials can't be committed by accident. Run `go install .` to put your local build on your `PATH` as `xscrub`.

See [AGENTS.md](AGENTS.md) for engineering standards and [SECURITY.md](SECURITY.md) for reporting vulnerabilities.

## License

[Apache License 2.0](LICENSE)
