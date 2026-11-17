package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dkarter/prboard/internal/board"
	"github.com/dkarter/prboard/internal/github"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	root := t.TempDir()
	return &Store{StateDir: filepath.Join(root, "state"), CacheDir: filepath.Join(root, "cache")}
}

func TestSettingsAndPrivateScopedCache(t *testing.T) {
	s := testStore(t)
	settings := Settings{Org: "work", Author: "alice"}
	if err := s.Remember(settings); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Settings(); err != nil || got != settings {
		t.Fatalf("got %+v, %v", got, err)
	}
	snapshot := github.Snapshot{Org: "work", Author: "alice", FetchedAt: time.Now(), PRs: []board.PR{
		{Repo: "work/app", Number: 1, UpdatedAt: time.Now(), Draft: true},
		{Repo: "work/archived", Number: 2, Archived: true},
	}}
	if err := s.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load("work", "alice", 14)
	if err != nil || len(got.PRs) != 1 || got.PRs[0].Column != board.Recent {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, scope := range [][2]string{{"other", "alice"}, {"work", "bob"}} {
		other, err := s.Load(scope[0], scope[1], 14)
		if err != nil || other.Org != "" {
			t.Fatalf("cache crossed scope: %+v, %v", other, err)
		}
	}
	for _, path := range []string{filepath.Join(s.StateDir, "settings.json"), s.cachePath("work", "alice")} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("saved data should be private: %v, %v", info, err)
		}
	}
}

func TestCorruptAndOutOfScopeCache(t *testing.T) {
	s := testStore(t)
	if err := os.MkdirAll(s.CacheDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := s.cachePath("work", "alice")
	for _, value := range []string{
		`not json`,
		`{"version":1,"snapshot":{"org":"work","author":"alice"}}`,
		`{"version":2,"snapshot":{"org":"personal","author":"alice"}}`,
		`{"version":2,"snapshot":{"org":"work","author":"alice","prs":[{"repo":"personal/app","number":1}]}}`,
	} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Load("work", "alice", 14); err == nil {
			t.Errorf("accepted corrupt/out-of-scope cache: %s", value)
		}
	}
}
