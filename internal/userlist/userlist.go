// Package userlist reads the accounts to unfollow from a plain text file,
// one account per line, written as a handle, a profile URL or a numeric
// user ID.
package userlist

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// MaxFileSize caps the size of a user list. One million handles fit with room
// to spare.
const MaxFileSize = 32 << 20

// User is one account, known by its numeric ID or its handle. Exactly one of
// the two is set.
type User struct {
	ID     string // numeric user ID
	Handle string // handle without the @, lower case
}

// String returns the user as "@handle", or the numeric ID.
func (u User) String() string {
	if u.Handle != "" {
		return "@" + u.Handle
	}
	return u.ID
}

var (
	// X handles have at most 15 characters; a few very old accounts have
	// longer ones, so up to 20 are accepted.
	handleRE = regexp.MustCompile(`^[A-Za-z0-9_]{1,20}$`)
	// User IDs are unsigned 64-bit integers.
	idRE = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// profileHosts are the hosts whose profile URLs are accepted.
var profileHosts = map[string]bool{
	"x.com": true, "www.x.com": true, "mobile.x.com": true,
	"twitter.com": true, "www.twitter.com": true, "mobile.twitter.com": true,
}

// Open reads a user list from the file at path.
func Open(path string) ([]User, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the user list path is chosen by the local user running the CLI.
	if err != nil {
		return nil, err
	}
	users, err := Parse(f)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return users, nil
}

// Parse reads a user list: one account per line, as @handle, handle, a
// profile URL (https://x.com/handle or https://x.com/i/user/<id>) or
// id:<numeric ID>. Blank lines and everything after a # are ignored. Bare
// numbers are rejected because they could be either a handle or an ID.
// Duplicates are dropped; the order of the file is kept.
//
// Errors name the line number but never repeat the line's contents.
func Parse(r io.Reader) ([]User, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFileSize {
		return nil, fmt.Errorf("user list is larger than %d MiB", MaxFileSize>>20)
	}
	b = bytes.TrimPrefix(b, []byte("\xEF\xBB\xBF")) // a byte order mark from Windows editors

	var users []User
	seen := map[User]bool{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 1; sc.Scan(); n++ {
		line, _, _ := strings.Cut(sc.Text(), "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		u, perr := parseEntry(line)
		if perr != nil {
			return nil, fmt.Errorf("line %d: %w", n, perr)
		}
		if !seen[u] {
			seen[u] = true
			users = append(users, u)
		}
	}
	if err = sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, errors.New("a line is too long to be a handle, user ID or profile URL")
		}
		return nil, err
	}
	return users, nil
}

func parseEntry(s string) (User, error) {
	switch {
	case strings.HasPrefix(s, "@"):
		return handle(s[1:])
	case strings.HasPrefix(strings.ToLower(s), "id:"):
		return id(strings.TrimSpace(s[3:]))
	case strings.Contains(s, "/"):
		return fromURL(s)
	case idRE.MatchString(s):
		return User{}, errors.New(`a bare number is ambiguous: write @name for a handle or id:12345 for a user ID`)
	}
	return handle(s)
}

func handle(s string) (User, error) {
	if !handleRE.MatchString(s) {
		return User{}, errors.New("not a valid handle (letters, digits and _ only)")
	}
	return User{Handle: strings.ToLower(s)}, nil
}

func id(s string) (User, error) {
	if !idRE.MatchString(s) {
		return User{}, errors.New("not a valid numeric user ID")
	}
	return User{ID: s}, nil
}

// fromURL accepts https://x.com/<handle> and https://x.com/i/user/<id>, on
// x.com or twitter.com, with or without the scheme.
func fromURL(s string) (User, error) {
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !profileHosts[strings.ToLower(u.Hostname())] {
		return User{}, errors.New("not an x.com or twitter.com profile URL")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch {
	case len(parts) == 1 && parts[0] != "i":
		return handle(parts[0])
	case len(parts) == 3 && parts[0] == "i" && parts[1] == "user":
		return id(parts[2])
	}
	return User{}, errors.New("not a profile URL (expected https://x.com/<handle>)")
}
