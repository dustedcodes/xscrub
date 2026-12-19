package state

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestStoreResumes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.jsonl")

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Security invariant: progress file must be owner-only (0600).
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("state file mode = %o, want 600", perm)
	}
	if err = s.Record("post:1", "deleted"); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Simulate a crash mid-write.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"key":"post:2","sta`)
	f.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Done("post:1") || s.Done("post:2") {
		t.Fatal("want post:1 done and truncated post:2 not done")
	}
	if err = s.Record("post:3", "gone"); err != nil {
		t.Fatal(err)
	}
	s.Close()

	done, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !done["post:1"] || !done["post:3"] || len(done) != 2 {
		t.Errorf("done = %v, want post:1 and post:3", done)
	}
}

func TestStoreConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			key := fmt.Sprintf("post:%d", i)
			if rerr := s.Record(key, "removed"); rerr != nil {
				t.Errorf("Record(%s): %v", key, rerr)
			}
			if !s.Done(key) {
				t.Errorf("Done(%s) = false after Record", key)
			}
		})
	}
	wg.Wait()

	done, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 20 {
		t.Errorf("read %d keys, want 20", len(done))
	}
}

func TestReadAndOpenErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := Read(dir); err == nil {
		t.Error("expected error reading a directory as state file")
	}
	if _, err := Open(dir); err == nil {
		t.Error("expected error opening a directory as state file")
	}
}

func TestReadMissingFile(t *testing.T) {
	done, err := Read(filepath.Join(t.TempDir(), "nope.jsonl"))
	if err != nil || len(done) != 0 {
		t.Errorf("got %v, %v; want empty, nil", done, err)
	}
}

func FuzzRead(f *testing.F) {
	f.Add([]byte(`{"key":"post:1","status":"removed","at":"2026-12-14T00:00:00Z"}` + "\n"))
	f.Add([]byte(`{"key":"like:2"}` + "\n" + `{"key":"post:3","sta`))
	f.Add([]byte("not json\n\n{}"))
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "state.jsonl")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		done, err := Read(path)
		if err != nil {
			return // e.g. a line longer than the scanner allows: rejected, not a panic
		}
		for key := range done {
			if key == "" {
				t.Fatal("empty key recorded as done")
			}
		}
	})
}
