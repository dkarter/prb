// Package dispatch hands user-written instructions to a dedicated OpenCode
// agent. It never interrupts unrelated agents or resets an existing checkout.
package dispatch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/dkarter/prboard/internal/board"
	"github.com/dkarter/prboard/internal/config"
)

type Runner func(ctx context.Context, cwd, program string, args ...string) ([]byte, error)

type Client struct {
	Run       Runner
	Enabled   bool
	Home      string
	RepoPaths map[string]string
}

type Result struct {
	Agent     string
	Pane      string
	Workspace string
	Path      string
}

func New(paths map[string]string) *Client {
	home, _ := os.UserHomeDir()
	return &Client{Run: run, Enabled: os.Getenv("HERDR_ENV") == "1", Home: home, RepoPaths: paths}
}

func run(ctx context.Context, cwd, program string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.WaitDelay = cwd, time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		// HWT hooks can emit resolved environment values. Do not include their
		// output, full JSON, or the prompt in errors or logs.
		return nil, fmt.Errorf("%s failed (%w); inspect its workspace for details", program, err)
	}
	return out, nil
}

type workspace struct {
	ID       string `json:"workspace_id"`
	Worktree *struct {
		RepoName string `json:"repo_name"`
		RepoRoot string `json:"repo_root"`
	} `json:"worktree"`
}

type agent struct {
	Name      string `json:"name"`
	Kind      string `json:"agent"`
	Status    string `json:"agent_status"`
	Pane      string `json:"pane_id"`
	Workspace string `json:"workspace_id"`
	CWD       string `json:"cwd"`
}

func (c *Client) repoRoot(ctx context.Context, repo string) (string, error) {
	parts := strings.Split(repo, "/")
	var candidates []string
	if configured := c.RepoPaths[repo]; configured != "" {
		candidates = append(candidates, configured)
	}
	data, err := c.Run(ctx, "", "herdr", "workspace", "list")
	if err != nil {
		return "", err
	}
	var catalog struct {
		Result struct{ Workspaces []workspace }
	}
	if err := json.Unmarshal(data, &catalog); err != nil {
		return "", err
	}
	for _, w := range catalog.Result.Workspaces {
		if w.Worktree != nil && w.Worktree.RepoName == parts[1] {
			candidates = append(candidates, w.Worktree.RepoRoot)
		}
	}
	candidates = append(candidates, filepath.Join(c.Home, "dev", parts[1]))
	seen := map[string]bool{}
	for _, path := range candidates {
		if strings.HasPrefix(path, "~/") {
			path = filepath.Join(c.Home, strings.TrimPrefix(path, "~/"))
		}
		if seen[path] || !filepath.IsAbs(path) {
			continue
		}
		seen[path] = true
		// Verify repository identity without inspecting remote URLs, which
		// can contain credentials. gh resolves the remote internally.
		data, err := c.Run(ctx, path, "gh", "repo", "view", "--json", "url", "--jq", ".url")
		if err == nil && strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(string(data)), "/"), "https://github.com/"+repo) {
			return path, nil
		}
	}
	return "", fmt.Errorf("cannot find a local clone for %s; set repo_paths.%q in config.toml", repo, repo)
}

func canonicalURL(pr board.PR) (string, error) {
	parts := strings.Split(pr.Repo, "/")
	if len(parts) != 2 || !config.ValidName(parts[0]) || parts[1] == "" ||
		parts[1] == "." || parts[1] == ".." || pr.Number < 1 {
		return "", errors.New("invalid PR identity")
	}
	for _, r := range parts[1] {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.", r)) {
			return "", errors.New("invalid repository name")
		}
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", pr.Repo, pr.Number), nil
}

func (c *Client) branchMatches(ctx context.Context, path, branch string) error {
	out, err := c.Run(ctx, "", "git", "-C", path, "branch", "--show-current")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != branch {
		return errors.New("worktree branch changed; refusing to send to the wrong checkout")
	}
	return nil
}

func validOID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

func (c *Client) verifyCheckout(ctx context.Context, path, branch, head, repo string, number int) error {
	if err := c.branchMatches(ctx, path, branch); err != nil {
		return err
	}
	if _, err := c.Run(ctx, "", "git", "-C", path, "cat-file", "-e", head+"^{commit}"); err != nil {
		// Fetch objects only. Do not update the working tree, branch, or
		// FETCH_HEAD. The URL and PR ref are constructed from verified IDs.
		if _, err := c.Run(ctx, "", "git", "-C", path, "fetch", "--no-tags", "--no-write-fetch-head",
			"--no-recurse-submodules", "https://github.com/"+repo, fmt.Sprintf("refs/pull/%d/head", number)); err != nil {
			return errors.New("cannot fetch the canonical PR head to verify this checkout")
		}
	}
	// Accept a checkout at the PR head, ahead with local commits, or behind
	// on the same history. Divergent/ambiguous branches need manual review.
	if _, err := c.Run(ctx, "", "git", "-C", path, "merge-base", "--is-ancestor", head, "HEAD"); err == nil {
		return nil
	}
	if _, err := c.Run(ctx, "", "git", "-C", path, "merge-base", "--is-ancestor", "HEAD", head); err == nil {
		return nil
	}
	return errors.New("checkout and PR head have diverged; verify this worktree manually before dispatch")
}

func agentName(pr board.PR) string {
	hash := sha256.Sum256([]byte(strings.ToLower(pr.ID())))
	return fmt.Sprintf("prboard-%x", hash[:6])
}

func (c *Client) Send(ctx context.Context, pr board.PR, prompt string) (Result, error) {
	if !c.Enabled {
		return Result{}, errors.New("agent handoff requires running prboard inside Herdr")
	}
	if strings.TrimSpace(prompt) == "" || len(prompt) > 32*1024 {
		return Result{}, errors.New("write an instruction of at most 32 KB")
	}
	prURL, err := canonicalURL(pr)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	repo, err := c.repoRoot(ctx, pr.Repo)
	if err != nil {
		return Result{}, err
	}
	data, err := c.Run(ctx, repo, "gh", "pr", "view", fmt.Sprint(pr.Number), "--repo", "github.com/"+pr.Repo, "--json", "headRefName,headRefOid,isCrossRepository,state")
	if err != nil {
		return Result{}, err
	}
	var metadata struct {
		HeadRefName       string
		HeadRefOID        string
		IsCrossRepository bool
		State             string
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return Result{}, err
	}
	if metadata.State != "OPEN" || metadata.HeadRefName == "" || !validOID(metadata.HeadRefOID) {
		return Result{}, errors.New("PR is no longer open or its branch is unavailable")
	}
	if metadata.IsCrossRepository {
		return Result{}, errors.New("fork PR handoff needs a manually verified worktree; automatic dispatch is disabled")
	}
	data, err = c.Run(ctx, repo, "hwt", "list", "--cwd", repo)
	if err != nil {
		return Result{}, err
	}
	var trees struct {
		Result struct {
			Worktrees []struct {
				Branch    string
				Path      string
				Workspace string `json:"open_workspace_id"`
			}
		}
	}
	if err := json.Unmarshal(data, &trees); err != nil {
		return Result{}, err
	}
	var target Result
	for _, tree := range trees.Result.Worktrees {
		if tree.Branch == metadata.HeadRefName && tree.Workspace != "" {
			target.Path, target.Workspace = tree.Path, tree.Workspace
			break
		}
	}
	if target.Workspace == "" {
		// Reuse preserves uncommitted files and local commits. HWT chooses
		// configured paths and runs hooks only for a new checkout.
		data, err := c.Run(ctx, repo, "hwt", "checkout", "--cwd", repo, "--repo", "github.com/"+pr.Repo, "--reuse", "--json", prURL)
		if err != nil {
			return Result{}, err
		}
		var checked struct {
			Path      string
			Workspace string `json:"workspace_id"`
		}
		// Ignore environment/config fields: they may contain credentials.
		if err := json.Unmarshal(data, &checked); err != nil {
			return Result{}, errors.New("cannot decode HWT checkout identity")
		}
		target.Path, target.Workspace = checked.Path, checked.Workspace
	}
	if target.Path == "" || target.Workspace == "" {
		return Result{}, errors.New("HWT did not return a worktree path and workspace")
	}
	if err := c.verifyCheckout(ctx, target.Path, metadata.HeadRefName, metadata.HeadRefOID, pr.Repo, pr.Number); err != nil {
		return Result{}, err
	}
	target.Agent = agentName(pr)
	data, err = c.Run(ctx, "", "herdr", "agent", "list")
	if err != nil {
		return Result{}, err
	}
	var agents struct {
		Result struct{ Agents []agent }
	}
	if err := json.Unmarshal(data, &agents); err != nil {
		return Result{}, err
	}
	for _, existing := range agents.Result.Agents {
		if existing.Name != target.Agent {
			continue
		}
		if existing.Kind != "opencode" || existing.Workspace != target.Workspace ||
			filepath.Clean(existing.CWD) != filepath.Clean(target.Path) {
			return Result{}, errors.New("named agent belongs to another checkout; refusing to reuse it")
		}
		if existing.Status != "idle" && existing.Status != "done" {
			return Result{}, fmt.Errorf("%s is %s; prompt kept, no interruption sent", target.Agent, existing.Status)
		}
		target.Pane = existing.Pane
		break
	}
	if target.Pane == "" {
		// Give this card its own agent tab; never type into an unrelated pane.
		data, err := c.Run(ctx, "", "herdr", "tab", "create", "--workspace", target.Workspace, "--cwd", target.Path,
			"--label", fmt.Sprintf("PR #%d · OpenCode", pr.Number), "--no-focus")
		if err != nil {
			return Result{}, err
		}
		var created struct {
			Result struct {
				RootPane struct {
					ID string `json:"pane_id"`
				} `json:"root_pane"`
			}
		}
		if err := json.Unmarshal(data, &created); err != nil || created.Result.RootPane.ID == "" {
			return Result{}, errors.New("Herdr did not return the new agent pane")
		}
		target.Pane = created.Result.RootPane.ID
		if _, err := c.Run(ctx, "", "herdr", "agent", "start", target.Agent, "--kind", "opencode", "--pane", target.Pane, "--timeout", "45000"); err != nil {
			return Result{}, fmt.Errorf("agent tab %s created, but OpenCode did not start: %w", target.Pane, err)
		}
	}
	if err := c.verifyCheckout(ctx, target.Path, metadata.HeadRefName, metadata.HeadRefOID, pr.Repo, pr.Number); err != nil {
		return Result{}, err
	}
	// Only the canonical PR identity and the user's text become instructions.
	// Remote titles, comments, and other metadata are deliberately excluded.
	instruction := "Work on GitHub PR " + prURL + ".\n\n" + prompt
	if _, err := c.Run(ctx, "", "herdr", "agent", "prompt", target.Agent, instruction); err != nil {
		return Result{}, fmt.Errorf("agent %s is available in %s, but submission failed; inspect before retrying: %w", target.Agent, target.Pane, err)
	}
	return target, nil
}
