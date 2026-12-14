// Package state keeps an append-only record of purged items so that an
// interrupted or rate-limited run can be resumed without repeating (and, in
// API mode, paying for) work that is already done.
package state

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"sync"
	"time"
)

type entry struct {
	Key    string    `json:"key"`
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

// Read returns the keys recorded in the file at path. A missing file is empty.
func Read(path string) (map[string]bool, error) {
	done := map[string]bool{}
	b, err := os.ReadFile(path) //nolint:gosec // G304: the progress file path is chosen by the local user running the CLI.
	if errors.Is(err, fs.ErrNotExist) {
		return done, nil
	}
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		var e entry
		// A line cut short by a crash is skipped; that item is simply retried.
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Key != "" {
			done[e.Key] = true
		}
	}
	return done, sc.Err()
}

// Store appends finished items to a JSON Lines file.
type Store struct {
	mu   sync.Mutex
	f    *os.File
	done map[string]bool
}

// Open loads the file at path, creating it if needed.
func Open(path string) (*Store, error) {
	done, err := Read(path)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600) //nolint:gosec // G304: the progress file path is chosen by the local user running the CLI.
	if err != nil {
		return nil, err
	}
	if err = terminateLastLine(f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return &Store{f: f, done: done}, nil
}

// terminateLastLine makes sure a crash-truncated last line doesn't swallow
// the next entry.
func terminateLastLine(f *os.File) error {
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return err
	}
	last := make([]byte, 1)
	if _, err = f.ReadAt(last, info.Size()-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	_, err = f.Write([]byte("\n"))
	return err
}

// Done reports whether key was recorded.
func (s *Store) Done(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done[key]
}

// Record appends key with its status.
func (s *Store) Record(key, status string) error {
	b, err := json.Marshal(entry{Key: key, Status: status, At: time.Now().UTC()})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.f.Write(append(b, '\n')); err != nil {
		return err
	}
	s.done[key] = true
	return nil
}

// Close closes the file.
func (s *Store) Close() error { return s.f.Close() }
