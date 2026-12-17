package userlist

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	in := "\xEF\xBB\xBF# people to unfollow\r\n" +
		"@Jack\r\n" +
		"\n" +
		"elonmusk   # trailing comment\n" +
		"  @jack  \n" + // duplicate, other case
		"https://x.com/NASA\n" +
		"twitter.com/nasa/\n" + // duplicate
		"https://mobile.twitter.com/some_one?lang=en\n" +
		"https://x.com/i/user/783214\n" +
		"id:12\n" +
		"ID: 13\n" +
		"@1234\n" +
		"id:783214\n" // duplicate
	got, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := []User{
		{Handle: "jack"},
		{Handle: "elonmusk"},
		{Handle: "nasa"},
		{Handle: "some_one"},
		{ID: "783214"},
		{ID: "12"},
		{ID: "13"},
		{Handle: "1234"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Parse = %+v\nwant   %+v", got, want)
	}
}

func TestParseEmpty(t *testing.T) {
	got, err := Parse(strings.NewReader("\n# nothing here\n   \n"))
	if err != nil || len(got) != 0 {
		t.Errorf("Parse = %v, %v; want no users", got, err)
	}
}

func TestParseRejects(t *testing.T) {
	for _, line := range []string{
		"987654",                        // ambiguous
		"@",                             // empty handle
		"@has space",                    // invalid character
		"bad-handle",                    // invalid character
		"@abcdefghijklmnopqrstu",        // 21 characters
		"id:abc",                        // not numeric
		"id:123456789012345678901",      // 21 digits
		"https://evil.example/jack",     // foreign host
		"https://x.com.evil.example/a",  // foreign host
		"javascript://x.com/jack",       // unexpected scheme
		"https://x.com/jack/status/1",   // a post, not a profile
		"https://x.com/i/flow/login",    // not a profile
		"https://x.com/i",               // not a profile
		"https://x.com/",                // no handle
		"https://x.com/i/user/abc",      // non-numeric ID
		"https://user:pw@evil.example/", // foreign host
	} {
		_, err := Parse(strings.NewReader("ok_one\n" + line + "\n"))
		if err == nil {
			t.Errorf("%q: expected error", line)
			continue
		}
		if !strings.HasPrefix(err.Error(), "line 2:") {
			t.Errorf("%q: error %q should name line 2", line, err)
		}
		if strings.Contains(err.Error(), line) {
			t.Errorf("%q: error %q must not echo the input", line, err)
		}
	}
}

func TestParseRejectsOversizedInput(t *testing.T) {
	if _, err := Parse(strings.NewReader(strings.Repeat("a", 70_000))); err == nil {
		t.Error("expected error for a line that is too long")
	}
	big := strings.Repeat("abcdefghij\n", MaxFileSize/11+1)
	if _, err := Parse(strings.NewReader(big)); err == nil {
		t.Error("expected error for a file over the size limit")
	}
}

func TestOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.txt")
	if err := os.WriteFile(path, []byte("@a\n@b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Open(path)
	if err != nil || len(got) != 2 {
		t.Errorf("Open = %v, %v", got, err)
	}
	if _, err := Open(filepath.Join(t.TempDir(), "missing.txt")); err == nil {
		t.Error("expected error for a missing file")
	}
}

func TestString(t *testing.T) {
	if s := (User{Handle: "jack"}).String(); s != "@jack" {
		t.Errorf("handle String = %q", s)
	}
	if s := (User{ID: "12"}).String(); s != "12" {
		t.Errorf("ID String = %q", s)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("@jack\nhttps://x.com/i/user/12\nid:3\n# c\n")
	f.Add("x.com/a/b\n12345\n\xEF\xBB\xBF")
	f.Add("https://[::1]:80/%zz")
	f.Fuzz(func(t *testing.T, in string) {
		users, err := Parse(strings.NewReader(in))
		if err != nil {
			return
		}
		seen := map[User]bool{}
		for _, u := range users {
			if (u.ID == "") == (u.Handle == "") {
				t.Fatalf("user %+v must have exactly one of ID and Handle", u)
			}
			if u.ID != "" && !idRE.MatchString(u.ID) {
				t.Fatalf("invalid ID %q", u.ID)
			}
			if u.Handle != "" && (!handleRE.MatchString(u.Handle) || u.Handle != strings.ToLower(u.Handle)) {
				t.Fatalf("invalid handle %q", u.Handle)
			}
			if seen[u] {
				t.Fatalf("duplicate %+v", u)
			}
			seen[u] = true
		}
	})
}
