// Package store holds the local cache and the audit log.
package store

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Store struct {
	dir string
	mu  sync.Mutex
}

func New(home string) (*Store, error) {
	return &Store{dir: home}, os.MkdirAll(filepath.Join(home, "cache"), 0o700)
}

type entry struct {
	At   time.Time       `json:"at"`
	Data json.RawMessage `json:"data"`
}

func (s *Store) path(key string) string { return filepath.Join(s.dir, "cache", key+".json") }

func (s *Store) Save(key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if b, err = json.Marshal(entry{time.Now(), b}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tmp := s.path(key) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(key))
}

// Load fills v from the cache and reports when it was saved (zero if absent).
func (s *Store) Load(key string, v any) time.Time {
	b, err := os.ReadFile(s.path(key))
	if err != nil {
		return time.Time{}
	}
	var e entry
	if json.Unmarshal(b, &e) != nil || json.Unmarshal(e.Data, v) != nil {
		return time.Time{}
	}
	return e.At
}

// Event is one action taken from Omega.
type Event struct {
	At     time.Time `json:"at"`
	Target string    `json:"target"`
	Action string    `json:"action"`
	Error  string    `json:"error,omitempty"`
}

func (s *Store) auditPath() string { return filepath.Join(s.dir, "audit.jsonl") }

func (s *Store) Audit(e Event) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(s.auditPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// Events returns up to n events, newest first.
func (s *Store) Events(n int) []Event {
	f, err := os.Open(s.auditPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	var all []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			all = append(all, e)
		}
	}
	out := make([]Event, 0, min(n, len(all)))
	for i := len(all) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, all[i])
	}
	return out
}
