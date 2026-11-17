package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/dkarter/prboard/internal/app"
	"github.com/dkarter/prboard/internal/config"
	"github.com/dkarter/prboard/internal/dispatch"
	"github.com/dkarter/prboard/internal/tui"
)

func run() error {
	cfg, err := config.Load(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	service, initial, notice := app.New(cfg)
	dispatcher := dispatch.New(cfg.RepoPaths)
	cfg = service.Config
	if cfg.JSON {
		if cfg.Org == "" {
			return errors.New("select an organization in the TUI first, or pass --org")
		}
		snapshot, err := service.Refresh(ctx, cfg.Org, initial, nil)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(snapshot)
	}
	_, err = tea.NewProgram(tui.New(ctx, cfg, service.Refresh, tui.Options{
		Initial: initial, Notice: notice, Organizations: service.Organizations, Select: service.Select,
		Send: dispatcher.Send,
	}), tea.WithContext(ctx)).Run()
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return nil
	}
	return err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "prboard:", err)
		os.Exit(1)
	}
}
