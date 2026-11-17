package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

type Config struct {
	Org       string            `toml:"org"`
	Author    string            `toml:"author"`
	Interval  string            `toml:"interval"`
	StaleDays int               `toml:"stale_days"`
	Workers   int               `toml:"workers"`
	RepoPaths map[string]string `toml:"repo_paths"`
	JSON      bool              `toml:"-"`
	Demo      bool              `toml:"-"`
	Period    time.Duration     `toml:"-"`
}

var name = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)

func ValidName(value string) bool { return name.MatchString(value) }

func DefaultPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "prboard", "config.toml")
}

func Load(args []string, out io.Writer) (Config, error) {
	c := Config{Interval: "60s", StaleDays: 14, Workers: 4}
	// Read only the explicitly selected config, regardless of flag order.
	path, explicit := DefaultPath(), false
	for i, arg := range args {
		if arg == "--config" || arg == "-config" {
			if i+1 >= len(args) {
				return c, errors.New("--config requires a path")
			}
			path, explicit = args[i+1], true
		} else if value, ok := strings.CutPrefix(arg, "--config="); ok {
			path, explicit = value, true
		} else if value, ok := strings.CutPrefix(arg, "-config="); ok {
			path, explicit = value, true
		}
	}
	data, err := os.ReadFile(path)
	if err == nil {
		if err := toml.Unmarshal(data, &c); err != nil {
			return c, fmt.Errorf("config: %w", err)
		}
	} else if explicit || !errors.Is(err, os.ErrNotExist) {
		return c, fmt.Errorf("config: %w", err)
	}
	fs := flag.NewFlagSet("prboard", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&path, "config", path, "configuration file")
	fs.StringVar(&c.Org, "org", c.Org, "GitHub organization (default: remembered TUI selection)")
	fs.StringVar(&c.Author, "author", c.Author, "PR author (default: logged-in GitHub user)")
	fs.StringVar(&c.Interval, "interval", c.Interval, "refresh interval, e.g. 60s or 5m")
	fs.IntVar(&c.StaleDays, "stale-days", c.StaleDays, "days without updates before a draft is old")
	fs.IntVar(&c.Workers, "workers", c.Workers, "concurrent GitHub requests (1–8)")
	fs.BoolVar(&c.JSON, "json", false, "fetch once and write JSON instead of starting the TUI")
	fs.BoolVar(&c.Demo, "demo", false, "use synthetic PRs without GitHub access")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() != 0 {
		return c, fmt.Errorf("unexpected argument: %s", fs.Arg(0))
	}
	if c.Demo && c.Org == "" {
		c.Org = "example"
	}
	if c.Org != "" && !ValidName(c.Org) {
		return c, errors.New("--org must be a GitHub organization name")
	}
	if c.Author != "" && !name.MatchString(c.Author) {
		return c, errors.New("--author must be a GitHub username")
	}
	c.Period, err = time.ParseDuration(c.Interval)
	if err != nil || c.Period < 15*time.Second || c.Period > 24*time.Hour {
		return c, errors.New("--interval must be between 15s and 24h")
	}
	if c.StaleDays < 1 || c.StaleDays > 3650 {
		return c, errors.New("--stale-days must be between 1 and 3650")
	}
	if c.Workers < 1 || c.Workers > 8 {
		return c, errors.New("--workers must be between 1 and 8")
	}
	return c, nil
}
