package config

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigPrecedenceAndValidation(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("org = 'work'\ninterval = '2m'\nstale_days = 21\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--config=", "-config="} {
		got, err := Load([]string{flag + path, "--interval", "30s"}, io.Discard)
		if err != nil || got.Org != "work" || got.Period != 30*time.Second || got.StaleDays != 21 {
			t.Fatalf("got %+v, err %v", got, err)
		}
	}
	for _, args := range [][]string{
		{"--org", "work org"},
		{"--org", "work", "--author", "alice is:closed"},
		{"--org", "work", "--interval", "1s"},
		{"--org", "work", "--stale-days", "0"},
		{"--org", "work", "--workers", "99"},
		{"--org", "work", "unexpected"},
		{"--config", filepath.Join(t.TempDir(), "missing")},
	} {
		if _, err := Load(args, io.Discard); err == nil {
			t.Errorf("accepted invalid arguments %v", args)
		}
	}
}

func TestDemoNeedsNoOrganization(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg, err := Load([]string{"--demo"}, io.Discard)
	if err != nil || cfg.Org != "example" {
		t.Fatalf("got %+v, err %v", cfg, err)
	}
}
