// Package app coordinates live GitHub data, cached snapshots, and preferences.
package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/dkarter/prboard/internal/board"
	"github.com/dkarter/prboard/internal/config"
	"github.com/dkarter/prboard/internal/demo"
	"github.com/dkarter/prboard/internal/github"
	"github.com/dkarter/prboard/internal/storage"
)

type Service struct {
	Client   *github.Client
	Store    *storage.Store
	Config   config.Config
	mu       sync.Mutex
	settings storage.Settings
}

func New(cfg config.Config) (*Service, github.Snapshot, string) {
	s := &Service{Client: github.New(), Store: storage.New(), Config: cfg}
	if cfg.Demo {
		return s, github.Snapshot{}, ""
	}
	settings, err := s.Store.Settings()
	notice := ""
	if err != nil {
		notice = "Could not read saved selection: " + err.Error()
	}
	if config.ValidName(settings.Org) && (settings.Author == "" || config.ValidName(settings.Author)) {
		s.settings = settings
	}
	if cfg.Org == "" {
		s.Config.Org = s.settings.Org
	}
	author := cfg.Author
	if author == "" {
		author = s.settings.Author
	}
	var initial github.Snapshot
	if s.Config.Org != "" && author != "" {
		initial, err = s.Store.Load(s.Config.Org, author, cfg.StaleDays)
		if err != nil {
			notice = err.Error()
		}
	}
	return s, initial, notice
}

func (s *Service) Organizations(ctx context.Context) ([]string, error) {
	if s.Config.Demo {
		return []string{"example", "work"}, nil
	}
	return s.Client.Organizations(ctx)
}

// Select persists the choice without rewriting the user's TOML config.
func (s *Service) Select(ctx context.Context, org string) (github.Snapshot, error) {
	if !config.ValidName(org) {
		return github.Snapshot{}, errors.New("enter a valid organization name")
	}
	if s.Config.Demo {
		return github.Snapshot{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return github.Snapshot{}, err
	}
	settings := s.settings
	settings.Org = org
	if s.Config.Author != "" {
		settings.Author = s.Config.Author
	}
	if err := s.Store.Remember(settings); err != nil {
		return github.Snapshot{}, err
	}
	s.settings = settings
	if settings.Author == "" {
		return github.Snapshot{}, nil
	}
	return s.Store.Load(org, settings.Author, s.Config.StaleDays)
}

func (s *Service) Refresh(ctx context.Context, org string, previous github.Snapshot, emit func(github.Progress)) (github.Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if !config.ValidName(org) {
		return github.Snapshot{}, errors.New("select an organization before refreshing")
	}
	if s.Config.Demo {
		return demo.Snapshot(org, s.Config.StaleDays), nil
	}
	if emit == nil {
		emit = func(github.Progress) {}
	}
	emit(github.Progress{Stage: "Identifying GitHub user"})
	author := s.Config.Author
	if author == "" {
		login, err := s.Client.Login(ctx)
		if err != nil {
			return github.Snapshot{}, err
		}
		author = login
	}
	if !config.ValidName(author) {
		return github.Snapshot{}, errors.New("GitHub returned an invalid username")
	}
	if previous.Author != "" && !strings.EqualFold(previous.Author, author) {
		// Do not retain another author's cards after an account switch.
		previous = github.Snapshot{}
		empty := github.Snapshot{Org: org, Author: author, PRs: []board.PR{}}
		emit(github.Progress{Stage: "GitHub user changed", Snapshot: &empty})
	}
	if previous.Org == "" {
		cached, err := s.Store.Load(org, author, s.Config.StaleDays)
		if err == nil && cached.Org != "" {
			previous = cached
			emit(github.Progress{Stage: "Showing cached PRs", Snapshot: &cached})
		}
	}
	s.mu.Lock()
	if ctx.Err() == nil {
		s.settings = storage.Settings{Org: org, Author: author}
		if err := s.Store.Remember(s.settings); err != nil {
			emit(github.Progress{Warning: "Could not save selection: " + err.Error()})
		}
	}
	s.mu.Unlock()
	working := previous
	var lastSaved time.Time
	// Progress callbacks are serialized by the GitHub client. Persist partial
	// results too, so a slow or interrupted first refresh is still useful.
	snapshot, err := s.Client.FetchProgress(ctx, org, author, s.Config.StaleDays, s.Config.Workers, previous, func(p github.Progress) {
		if ctx.Err() != nil {
			return
		}
		working = github.ApplyProgress(working, p)
		emit(p)
		if p.PR != nil && (lastSaved.IsZero() || time.Since(lastSaved) >= time.Second) {
			if saveErr := s.Store.Save(working); saveErr != nil {
				emit(github.Progress{Warning: "Could not save cache: " + saveErr.Error()})
			}
			lastSaved = time.Now()
		}
	})
	if err == nil && ctx.Err() == nil {
		if saveErr := s.Store.Save(snapshot); saveErr != nil {
			emit(github.Progress{Warning: "Could not save cache: " + saveErr.Error()})
		}
	}
	return snapshot, err
}
