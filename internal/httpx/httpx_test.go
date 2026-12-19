package httpx

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type body struct {
	io.Reader
	closeErr error
	closed   *bool
}

func (b body) Close() error { *b.closed = true; return b.closeErr }

type fakeTransport struct{ resp *http.Response }

func (f fakeTransport) RoundTrip(*http.Request) (*http.Response, error) { return f.resp, nil }

func newRequest(t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestDo(t *testing.T) {
	var closed bool
	c := &http.Client{Transport: fakeTransport{&http.Response{
		StatusCode: http.StatusTeapot,
		Header:     http.Header{"X-Test": {"1"}},
		Body:       body{Reader: strings.NewReader("0123456789"), closed: &closed},
	}}}
	resp, err := Do(c, newRequest(t), 4)
	if err != nil || string(resp.Body) != "0123" || resp.Status != 418 || resp.Header.Get("X-Test") != "1" {
		t.Errorf("got %+v, %v; want status 418 and first 4 bytes", resp, err)
	}
	if !closed {
		t.Error("body was not closed")
	}

	closeErr := errors.New("close failed")
	c = &http.Client{Transport: fakeTransport{&http.Response{
		Body: body{Reader: strings.NewReader("x"), closeErr: closeErr, closed: &closed},
	}}}
	if _, err := Do(c, newRequest(t), 10); !errors.Is(err, closeErr) {
		t.Errorf("err = %v, want close error", err)
	}
}

func TestSnippet(t *testing.T) {
	if got := Snippet([]byte("short")); got != "short" {
		t.Errorf("Snippet(short) = %q", got)
	}
	long := strings.Repeat("é", 400) // 2 bytes per rune: the cut lands mid-rune
	got := Snippet([]byte(long))
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || len(got) > 300+len("…") {
		t.Errorf("Snippet(long) = %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
}

func TestResetTime(t *testing.T) {
	now := time.Unix(1000, 0)
	for header, want := range map[string]time.Time{
		"2000000000": time.Unix(2000000000, 0),
		"":           now.Add(time.Minute),
		"soon":       now.Add(time.Minute),
		"-5":         now.Add(time.Minute),
	} {
		h := http.Header{}
		if header != "" {
			h.Set("X-Rate-Limit-Reset", header)
		}
		if got := ResetTime(h, now, time.Minute); !got.Equal(want) {
			t.Errorf("ResetTime(%q) = %v, want %v", header, got, want)
		}
	}
}

func FuzzSnippet(f *testing.F) {
	f.Add([]byte("hello"))
	f.Add([]byte(strings.Repeat("€", 200)))
	f.Fuzz(func(t *testing.T, b []byte) {
		got := Snippet(b)
		if len(b) <= 300 && got != string(b) {
			t.Fatalf("short input changed: %q -> %q", b, got)
		}
		if utf8.Valid(b) && !utf8.ValidString(got) {
			t.Fatalf("valid UTF-8 input produced invalid output %q", got)
		}
	})
}
