// Package storage persists preferences and scoped, non-authoritative PR caches.
package storage

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dkarter/prboard/internal/board"
	"github.com/dkarter/prboard/internal/github"
)

type Settings struct {
	Org    string `json:"org"`
	Author string `json:"author"`
}

type Store struct {
	StateDir string
	CacheDir string
	mu       sync.Mutex
}

func New() *Store {
	home, _ := os.UserHomeDir()
	state, cache := os.Getenv("XDG_STATE_HOME"), os.Getenv("XDG_CACHE_HOME")
	if state == "" {
		state = filepath.Join(home, ".local", "state")
	}
	if cache == "" {
		cache = filepath.Join(home, ".cache")
	}
	return &Store{StateDir: filepath.Join(state, "prboard"), CacheDir: filepath.Join(cache, "prboard")}
}

func decode(path string, dst any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	// Treat cache contents as untrusted. A bad file must not exhaust memory.
	data, err := io.ReadAll(io.LimitReader(file, 10*1024*1024+1))
	if err != nil {
		return err
	}
	if len(data) > 10*1024*1024 {
		return errors.New("saved data exceeds 10 MB")
	}
	return json.Unmarshal(data, dst)
}

func (s *Store) Settings() (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var settings Settings
	err := decode(filepath.Join(s.StateDir, "settings.json"), &settings)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return settings, err
}

func (s *Store) Remember(settings Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return write(filepath.Join(s.StateDir, "settings.json"), settings)
}

func (s *Store) cachePath(org, author string) string {
	key := sha256.Sum256([]byte(strings.ToLower(org) + "\x00" + strings.ToLower(author)))
	return filepath.Join(s.CacheDir, fmt.Sprintf("%x.json", key))
}

type cached struct {
	Version  int             `json:"version"`
	Snapshot github.Snapshot `json:"snapshot"`
}

func (s *Store) Load(org, author string, staleDays int) (github.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var data cached
	err := decode(s.cachePath(org, author), &data)
	if errors.Is(err, os.ErrNotExist) {
		return github.Snapshot{}, nil
	}
	if err != nil {
		return github.Snapshot{}, fmt.Errorf("read cache: %w", err)
	}
	snapshot := data.Snapshot
	if data.Version != 2 || !strings.EqualFold(snapshot.Org, org) ||
		!strings.EqualFold(snapshot.Author, author) || len(snapshot.PRs) > 1000 {
		return github.Snapshot{}, errors.New("cache version or scope does not match")
	}
	seen := map[string]bool{}
	active := make([]board.PR, 0, len(snapshot.PRs))
	for _, pr := range snapshot.PRs {
		parts := strings.Split(pr.Repo, "/")
		if len(parts) != 2 || !strings.EqualFold(parts[0], org) || pr.Number < 1 || seen[pr.ID()] {
			return github.Snapshot{}, errors.New("cache contains an invalid or out-of-scope PR")
		}
		seen[pr.ID()] = true
		if !pr.Archived {
			active = append(active, board.Classify(pr, time.Now(), staleDays))
		}
	}
	snapshot.PRs = active
	board.Sort(snapshot.PRs)
	return snapshot, nil
}

func (s *Store) Save(snapshot github.Snapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot = github.ApplyProgress(snapshot, github.Progress{})
	return write(s.cachePath(snapshot.Org, snapshot.Author), cached{Version: 2, Snapshot: snapshot})
}

func write(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".prboard-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name()) // Only our own temporary file, after rename or failure.
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
