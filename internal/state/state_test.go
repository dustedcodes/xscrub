package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoreResumes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.jsonl")

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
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
