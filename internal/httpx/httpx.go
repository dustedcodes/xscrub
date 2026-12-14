// Package httpx holds the small HTTP helpers shared by the X clients:
// sending a request and reading a bounded body, safe error snippets, and
// rate-limit headers.
package httpx

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"
)

// MaxBody caps how much of a response is read. X's JSON responses are a few
// kilobytes; the x.com JavaScript bundle is the largest thing fetched.
const MaxBody = 32 << 20

// Response is a fully read HTTP response.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Do sends req, reads at most limit bytes of the body and always closes it.
func Do(c *http.Client, req *http.Request, limit int64) (Response, error) {
	resp, err := c.Do(req) //nolint:gosec // G704: callers only target fixed X endpoints; the one URL read from a response (x.com's script bundle) is host-checked by xweb.checkScriptHost.
	if err != nil {
		return Response{}, err
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if cerr := resp.Body.Close(); cerr != nil && err == nil {
		err = fmt.Errorf("closing response body: %w", cerr)
	}
	if err != nil {
		return Response{}, err
	}
	return Response{Status: resp.StatusCode, Header: resp.Header, Body: b}, nil
}

// Snippet shortens a response body for an error message. Bodies from X never
// contain the caller's credentials, but they are still truncated so an
// unexpected HTML page doesn't flood the terminal.
func Snippet(b []byte) string {
	const maxLen = 300
	if len(b) <= maxLen {
		return string(b)
	}
	cut := maxLen
	for cut > 0 && !utf8.RuneStart(b[cut]) {
		cut--
	}
	return string(b[:cut]) + "…"
}

// ResetTime reads X's x-rate-limit-reset header (Unix seconds), or falls
// back to now+fallback when it is missing or malformed.
func ResetTime(h http.Header, now time.Time, fallback time.Duration) time.Time {
	if s := h.Get("x-rate-limit-reset"); s != "" {
		if secs, err := strconv.ParseInt(s, 10, 64); err == nil && secs > 0 {
			return time.Unix(secs, 0)
		}
	}
	return now.Add(fallback)
}
