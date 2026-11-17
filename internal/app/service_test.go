package app

import (
	"context"
	"testing"

	"github.com/dkarter/prboard/internal/board"
	"github.com/dkarter/prboard/internal/config"
	"github.com/dkarter/prboard/internal/github"
	"github.com/dkarter/prboard/internal/storage"
)

func TestStartupRestoresSelectionAndCacheWithoutNetwork(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	store := storage.New()
	if err := store.Remember(storage.Settings{Org: "work", Author: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(github.Snapshot{Org: "work", Author: "alice", PRs: []board.PR{{Repo: "work/app", Number: 1}}}); err != nil {
		t.Fatal(err)
	}
	service, initial, notice := New(config.Config{StaleDays: 14})
	if service.Config.Org != "work" || len(initial.PRs) != 1 || notice != "" {
		t.Fatalf("selection/cache not restored: %+v %+v %s", service.Config, initial, notice)
	}
	overridden, initial, _ := New(config.Config{Org: "other", StaleDays: 14})
	if overridden.Config.Org != "other" || len(initial.PRs) != 0 {
		t.Fatal("explicit org must override remembered org without mixing caches")
	}
	if _, err := service.Select(context.Background(), "other"); err != nil {
		t.Fatal(err)
	}
	remembered, _, _ := New(config.Config{StaleDays: 14})
	if remembered.Config.Org != "other" {
		t.Fatal("TUI selection was not remembered")
	}
}

func TestSelectionSurvivesBeforeFirstSuccessfulLogin(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	service, _, _ := New(config.Config{StaleDays: 14})
	if _, err := service.Select(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	service, _, _ = New(config.Config{StaleDays: 14})
	if service.Config.Org != "work" {
		t.Fatal("organization choice lost while offline")
	}
}
