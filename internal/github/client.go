// Package github reads GitHub through gh, which owns authentication. It never
// reads tokens or performs writes.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dkarter/prboard/internal/board"
	"github.com/dkarter/prboard/internal/config"
)

type Runner func(context.Context, ...string) ([]byte, error)

type Client struct {
	Run Runner
}

func New() *Client { return &Client{Run: runGH} }

func runGH(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	// A stalled credential helper must not keep inherited output pipes open
	// after gh is cancelled.
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("gh: %s: %w", strings.TrimSpace(stderr.String()), err)
	}
	return out, nil
}

func (c *Client) graphql(ctx context.Context, query string, vars map[string]string, dst any) error {
	args := []string{"api", "graphql", "--hostname", "github.com", "-f", "query=" + query}
	keys := make([]string, 0, len(vars))
	for key := range vars {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		// GraphQL cursor, login, and query variables are all strings.
		args = append(args, "-f", key+"="+vars[key])
	}
	data, err := c.Run(ctx, args...)
	if err != nil {
		return err
	}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("decode GitHub response: %w", err)
	}
	if len(envelope.Errors) != 0 {
		return errors.New(envelope.Errors[0].Message)
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return errors.New("GitHub returned no data")
	}
	return json.Unmarshal(envelope.Data, dst)
}

func (c *Client) Login(ctx context.Context) (string, error) {
	data, err := c.Run(ctx, "api", "user", "--hostname", "github.com", "--jq", ".login")
	if err != nil {
		return "", fmt.Errorf("find GitHub user (run gh auth login first): %w", err)
	}
	login := strings.TrimSpace(string(data))
	if login == "" {
		return "", errors.New("GitHub returned an empty username")
	}
	return login, nil
}

type pageInfo struct {
	HasNextPage bool
	EndCursor   string
}

type reviewConnection struct {
	Nodes []struct {
		Author *struct {
			Login string
			Type  string `json:"__typename"`
		}
		State string
	}
	PageInfo pageInfo
}

func (r reviewConnection) reviews() []board.Review {
	reviews := make([]board.Review, 0, len(r.Nodes))
	for _, n := range r.Nodes {
		if n.Author != nil {
			reviews = append(reviews, board.Review{
				Login: n.Author.Login, Bot: n.Author.Type == "Bot", State: n.State,
			})
		}
	}
	return reviews
}

type pullRequest struct {
	ID               string
	Number           int
	Title            string
	URL              string
	IsDraft          bool
	UpdatedAt        time.Time
	BaseRefName      string
	HeadRefOID       string
	Mergeable        string
	MergeStateStatus string
	ReviewDecision   string
	Repository       struct {
		NameWithOwner string
		IsArchived    bool
	}
	LatestOpinionatedReviews reviewConnection
	BaseRef                  *struct {
		BranchProtectionRule *struct {
			RequiredStatusChecks []struct {
				Context string
				App     *struct{ DatabaseID int }
			}
		}
	}
}

type discovered struct {
	PR          board.PR
	ID          string
	Base        string
	Legacy      []requirement
	ReviewsPage pageInfo
}

const searchQuery = `query($search:String!, $cursor:String) {
  search(query:$search, type:ISSUE, first:100, after:$cursor) {
    issueCount pageInfo { hasNextPage endCursor }
    nodes { ... on PullRequest {
      id number title url isDraft updatedAt baseRefName headRefOid mergeable mergeStateStatus reviewDecision
      repository { nameWithOwner isArchived }
      baseRef { branchProtectionRule { requiredStatusChecks { context app { databaseId } } } }
      latestOpinionatedReviews(first:100) {
        pageInfo { hasNextPage endCursor }
        nodes { author { login __typename } state }
      }
    } }
  }
}`

func (c *Client) discover(ctx context.Context, org, author string) ([]discovered, error) {
	if !config.ValidName(org) || !config.ValidName(author) {
		return nil, errors.New("a valid organization and author are required")
	}
	var prs []discovered
	vars := map[string]string{"search": "is:pr is:open archived:false org:" + org + " author:" + author + " sort:updated-desc"}
	for {
		var resp struct {
			Search struct {
				IssueCount int
				PageInfo   pageInfo
				Nodes      []pullRequest
			}
		}
		if err := c.graphql(ctx, searchQuery, vars, &resp); err != nil {
			return nil, err
		}
		if resp.Search.IssueCount > 1000 {
			return nil, errors.New("more than 1,000 open PRs; refusing to show an incomplete board")
		}
		for _, p := range resp.Search.Nodes {
			if p.Repository.IsArchived {
				continue
			}
			parts := strings.Split(p.Repository.NameWithOwner, "/")
			if len(parts) != 2 || !strings.EqualFold(parts[0], org) || p.ID == "" {
				return nil, errors.New("GitHub returned a PR outside the requested organization")
			}
			d := discovered{
				ID: p.ID, Base: p.BaseRefName, ReviewsPage: p.LatestOpinionatedReviews.PageInfo,
				PR: board.PR{
					Repo: p.Repository.NameWithOwner, Number: p.Number, Title: p.Title, URL: p.URL,
					Draft: p.IsDraft, UpdatedAt: p.UpdatedAt, Mergeable: p.Mergeable,
					MergeState: p.MergeStateStatus, ReviewDecision: p.ReviewDecision,
					Reviews: p.LatestOpinionatedReviews.reviews(),
					HeadOID: p.HeadRefOID,
				},
			}
			if p.BaseRef != nil && p.BaseRef.BranchProtectionRule != nil {
				for _, check := range p.BaseRef.BranchProtectionRule.RequiredStatusChecks {
					r := requirement{Name: check.Context}
					if check.App != nil {
						r.App = &check.App.DatabaseID
					}
					d.Legacy = append(d.Legacy, r)
				}
			}
			prs = append(prs, d)
		}
		if !resp.Search.PageInfo.HasNextPage {
			return prs, nil
		}
		next := resp.Search.PageInfo.EndCursor
		if next == "" || vars["cursor"] == next {
			return nil, errors.New("GitHub returned an invalid search cursor")
		}
		vars["cursor"] = next
	}
}

type requirement struct {
	Name string `json:"context"`
	App  *int   `json:"integration_id"`
}

type branchRules struct {
	Required []requirement
	Error    string
}

func (c *Client) rules(ctx context.Context, repo, branch string) branchRules {
	data, err := c.Run(ctx, "api", "repos/"+repo+"/rules/branches/"+url.PathEscape(branch)+"?per_page=100", "--hostname", "github.com", "--paginate", "--slurp")
	if err != nil {
		return branchRules{Error: "Cannot read branch rules: " + err.Error()}
	}
	var pages [][]struct {
		Type       string
		Parameters struct {
			RequiredStatusChecks []requirement `json:"required_status_checks"`
		}
	}
	if err := json.Unmarshal(data, &pages); err != nil {
		return branchRules{Error: "Cannot decode branch rules: " + err.Error()}
	}
	result := branchRules{}
	for _, rules := range pages {
		for _, rule := range rules {
			switch rule.Type {
			case "required_status_checks":
				result.Required = append(result.Required, rule.Parameters.RequiredStatusChecks...)
			case "workflows":
				// Required workflow rules cannot be fully represented as named
				// status contexts. Do not turn an incomplete view green.
				result.Error = "Required workflow rules need verification in GitHub"
			}
		}
	}
	return result
}

type contextNode struct {
	Type       string `json:"__typename"`
	DatabaseID int
	Name       string
	Context    string
	Status     string
	Conclusion string
	State      string
	DetailsURL string
	TargetURL  string
	IsRequired bool
	StartedAt  time.Time
	CreatedAt  time.Time
	CheckSuite *struct {
		App *struct{ DatabaseID int }
	}
}

func (n contextNode) app() int {
	if n.CheckSuite != nil && n.CheckSuite.App != nil {
		return n.CheckSuite.App.DatabaseID
	}
	return 0
}

func (n contextNode) name() string {
	if n.Type == "StatusContext" {
		return n.Context
	}
	return n.Name
}

func (n contextNode) timestamp() time.Time {
	if n.Type == "StatusContext" {
		return n.CreatedAt
	}
	return n.StartedAt
}

func (n contextNode) check() board.Check {
	state, link := "unknown", n.DetailsURL
	if n.Type == "StatusContext" {
		link = n.TargetURL
		switch n.State {
		case "SUCCESS":
			state = "pass"
		case "PENDING", "EXPECTED":
			state = "pending"
		case "FAILURE", "ERROR":
			state = "fail"
		}
	} else if n.Status != "COMPLETED" {
		state = "pending"
	} else {
		switch n.Conclusion {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
			state = "pass"
		case "FAILURE", "CANCELLED", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE", "STALE":
			state = "fail"
		}
	}
	return board.Check{Name: n.name(), State: state, URL: link}
}

const checksQuery = `query($id:ID!, $cursor:String) {
  node(id:$id) { ... on PullRequest {
    mergeable mergeStateStatus reviewDecision headRefOid
    repository { isArchived }
    potentialMergeCommit { ...CheckCommit }
    commits(last:1) { nodes { commit { ...CheckCommit } } }
  } }
}
fragment CheckCommit on Commit {
    oid statusCheckRollup {
      contexts(first:100, after:$cursor) {
        checkRunCount statusContextCount
        pageInfo { hasNextPage endCursor }
        nodes {
          __typename
          ... on CheckRun {
            databaseId name status conclusion detailsUrl startedAt
            isRequired(pullRequestId:$id)
            checkSuite { app { databaseId } }
          }
          ... on StatusContext {
            context state targetUrl createdAt isRequired(pullRequestId:$id)
          }
        }
      }
    }
}`

type checkCommit struct {
	OID               string
	StatusCheckRollup *struct {
		Contexts struct {
			CheckRunCount      int
			StatusContextCount int
			PageInfo           pageInfo
			Nodes              []contextNode
		}
	}
}

type checkResponse struct {
	Node *struct {
		Mergeable            string
		MergeStateStatus     string
		ReviewDecision       string
		HeadRefOID           string
		Repository           struct{ IsArchived bool }
		PotentialMergeCommit *checkCommit
		Commits              struct {
			Nodes []struct {
				Commit checkCommit
			}
		}
	}
}

func (c *Client) checks(ctx context.Context, d *discovered, rules branchRules) board.CI {
	var nodes []contextNode
	vars := map[string]string{"id": d.ID}
	head, source, selectedOID := "", "", ""
	for {
		var resp checkResponse
		if err := c.graphql(ctx, checksQuery, vars, &resp); err != nil {
			return board.Summarize(nil, err.Error())
		}
		if resp.Node == nil || len(resp.Node.Commits.Nodes) != 1 {
			return board.Summarize(nil, "PR or head commit unavailable")
		}
		n := resp.Node
		if n.Repository.IsArchived {
			d.PR.Archived = true
			return board.Summarize(nil, "Repository archived")
		}
		d.PR.Mergeable, d.PR.MergeState, d.PR.ReviewDecision = n.Mergeable, n.MergeStateStatus, n.ReviewDecision
		d.PR.HeadOID = n.HeadRefOID
		if head != "" && head != n.HeadRefOID {
			return board.Summarize(nil, "Head changed during refresh; retrying next refresh")
		}
		head = n.HeadRefOID
		commit := n.Commits.Nodes[0].Commit
		if commit.OID != head {
			return board.Summarize(nil, "Checks do not match the current head")
		}
		currentSource := "head"
		if merge := n.PotentialMergeCommit; merge != nil && merge.StatusCheckRollup != nil {
			contexts := merge.StatusCheckRollup.Contexts
			if contexts.CheckRunCount+contexts.StatusContextCount > 0 || len(contexts.Nodes) > 0 {
				commit, currentSource = *merge, "test merge"
			}
		}
		if selectedOID != "" && (selectedOID != commit.OID || source != currentSource) {
			return board.Summarize(nil, "Applicable check commit changed during refresh")
		}
		selectedOID, source = commit.OID, currentSource
		rollup := commit.StatusCheckRollup
		if rollup == nil {
			break
		}
		nodes = append(nodes, rollup.Contexts.Nodes...)
		if !rollup.Contexts.PageInfo.HasNextPage {
			break
		}
		next := rollup.Contexts.PageInfo.EndCursor
		if next == "" || vars["cursor"] == next {
			return board.Summarize(nil, "Invalid checks pagination cursor")
		}
		vars["cursor"] = next
	}
	required := append([]requirement{}, rules.Required...)
	required = append(required, d.Legacy...)
	ci := requiredCI(nodes, required, rules.Error)
	ci.Source, ci.Commit = source, selectedOID
	return ci
}

func matches(n contextNode, r requirement) bool {
	return n.name() == r.Name && (r.App == nil || *r.App <= 0 || n.app() == *r.App)
}

// requiredCI adds expected-but-unreported checks and discards optional checks.
// Select the newest attempt per name/source so old failures cannot mask reruns.
func requiredCI(nodes []contextNode, required []requirement, ruleError string) board.CI {
	latest := map[string]contextNode{}
	for _, n := range nodes {
		key := fmt.Sprintf("%s/%s/%d", n.Type, n.name(), n.app())
		prev, ok := latest[key]
		newer := n.timestamp().After(prev.timestamp())
		if n.Type == "CheckRun" && n.DatabaseID != 0 && prev.DatabaseID != 0 {
			// Queued attempts have no startedAt yet. Monotonic check-run IDs
			// still put them after an older completed success.
			newer = n.DatabaseID > prev.DatabaseID
		}
		if !ok || newer {
			latest[key] = n
		}
	}
	var checks []board.Check
	for _, n := range latest {
		needed := n.IsRequired
		for _, r := range required {
			needed = needed || matches(n, r)
		}
		if needed {
			checks = append(checks, n.check())
		}
	}
	missing := map[string]bool{}
	for _, r := range required {
		found := false
		for _, n := range latest {
			found = found || matches(n, r)
		}
		if !found {
			name := r.Name
			if r.App != nil && *r.App > 0 {
				name += " (app " + strconv.Itoa(*r.App) + ")"
			}
			if !missing[name] {
				checks = append(checks, board.Check{Name: name, State: "missing"})
				missing[name] = true
			}
		}
	}
	sort.Slice(checks, func(i, j int) bool {
		if checks[i].Name == checks[j].Name {
			return checks[i].State < checks[j].State
		}
		return checks[i].Name < checks[j].Name
	})
	return board.Summarize(checks, ruleError)
}

func (c *Client) moreReviews(ctx context.Context, d *discovered) {
	const query = `query($id:ID!, $cursor:String) {
	  node(id:$id) { ... on PullRequest {
	    latestOpinionatedReviews(first:100, after:$cursor) {
	      pageInfo { hasNextPage endCursor }
	      nodes { author { login __typename } state }
	    }
	  } }
	}`
	for d.ReviewsPage.HasNextPage {
		var resp struct {
			Node *struct{ LatestOpinionatedReviews reviewConnection }
		}
		cursor := d.ReviewsPage.EndCursor
		err := c.graphql(ctx, query, map[string]string{"id": d.ID, "cursor": cursor}, &resp)
		if err != nil {
			d.PR.ReviewError = err.Error()
			return
		}
		if resp.Node == nil {
			d.PR.ReviewError = "PR unavailable"
			return
		}
		r := resp.Node.LatestOpinionatedReviews
		if r.PageInfo.HasNextPage && (r.PageInfo.EndCursor == "" || r.PageInfo.EndCursor == cursor) {
			d.PR.ReviewError = "Invalid reviews pagination cursor"
			return
		}
		d.PR.Reviews = append(d.PR.Reviews, r.reviews()...)
		d.ReviewsPage = r.PageInfo
	}
}

type Snapshot struct {
	Org       string     `json:"org"`
	Author    string     `json:"author"`
	FetchedAt time.Time  `json:"fetched_at"`
	Problems  int        `json:"problems"`
	PRs       []board.PR `json:"prs"`
}

type Progress struct {
	Stage     string
	Snapshot  *Snapshot
	PR        *board.PR
	Completed int
	Total     int
	Warning   string
}

// ApplyProgress returns an independent slice suitable for the UI or disk cache.
func ApplyProgress(snapshot Snapshot, p Progress) Snapshot {
	if p.Snapshot != nil {
		snapshot = *p.Snapshot
	}
	prs := make([]board.PR, 0, len(snapshot.PRs))
	for _, pr := range snapshot.PRs {
		if p.PR != nil && pr.ID() == p.PR.ID() {
			pr = *p.PR
		}
		if !pr.Archived {
			prs = append(prs, pr)
		}
	}
	snapshot.PRs = prs
	return snapshot
}

func (c *Client) Organizations(ctx context.Context) ([]string, error) {
	data, err := c.Run(ctx, "api", "user/orgs?per_page=100", "--hostname", "github.com", "--paginate", "--slurp")
	if err != nil {
		return nil, err
	}
	var pages [][]struct{ Login string }
	if err := json.Unmarshal(data, &pages); err != nil {
		return nil, err
	}
	var orgs []string
	for _, page := range pages {
		for _, org := range page {
			orgs = append(orgs, org.Login)
		}
	}
	sort.Strings(orgs)
	return orgs, nil
}

func (c *Client) Fetch(ctx context.Context, org, author string, staleDays, workers int) (Snapshot, error) {
	return c.FetchProgress(ctx, org, author, staleDays, workers, Snapshot{}, nil)
}

// FetchProgress publishes discovery immediately, then one result per PR. The
// callback is serialized even though enrichment runs in parallel.
func (c *Client) FetchProgress(ctx context.Context, org, author string, staleDays, workers int, previous Snapshot, emit func(Progress)) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if emit == nil {
		emit = func(Progress) {}
	}
	emit(Progress{Stage: "Finding open pull requests"})
	if author == "" {
		var err error
		author, err = c.Login(ctx)
		if err != nil {
			return Snapshot{}, err
		}
	}
	items, err := c.discover(ctx, org, author)
	if err != nil {
		return Snapshot{}, err
	}
	old := map[string]board.PR{}
	if strings.EqualFold(previous.Org, org) && strings.EqualFold(previous.Author, author) {
		for _, p := range previous.PRs {
			old[p.ID()] = p
		}
	}
	results := make([]board.PR, len(items))
	for i := range items {
		p := items[i].PR
		p.CI = board.Summarize(nil, "Refreshing required checks")
		if cached, ok := old[p.ID()]; ok && p.HeadOID != "" && cached.HeadOID == p.HeadOID {
			p.CI, p.CheckedAt = cached.CI, cached.CheckedAt
		}
		p.Refreshing = true
		if items[i].ReviewsPage.HasNextPage {
			p.ReviewError = "Loading remaining reviews"
		}
		results[i] = board.Classify(p, time.Now(), staleDays)
	}
	initial := Snapshot{Org: org, Author: author, PRs: append([]board.PR{}, results...)}
	if previous.Org == org && previous.Author == author {
		initial.FetchedAt = previous.FetchedAt
	}
	emit(Progress{Stage: "Refreshing required checks", Snapshot: &initial, Total: len(items)})
	// Lazy, shared branch-rule futures avoid a sequential preflight phase.
	type ruleFuture struct {
		ready chan struct{}
		value branchRules
	}
	rules := map[string]*ruleFuture{}
	var rulesMu sync.Mutex
	getRules := func(d discovered) branchRules {
		key := d.PR.Repo + ":" + d.Base
		rulesMu.Lock()
		future, found := rules[key]
		if !found {
			future = &ruleFuture{ready: make(chan struct{})}
			rules[key] = future
		}
		rulesMu.Unlock()
		if !found {
			future.value = c.rules(ctx, d.PR.Repo, d.Base)
			close(future.ready)
		}
		select {
		case <-future.ready:
			return future.value
		case <-ctx.Done():
			return branchRules{Error: ctx.Err().Error()}
		}
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	var progressMu sync.Mutex
	completed := 0
	for range max(1, workers) {
		wg.Go(func() {
			for i := range jobs {
				d := items[i]
				c.moreReviews(ctx, &d)
				d.PR.CI = c.checks(ctx, &d, getRules(d))
				d.PR.CheckedAt = time.Now()
				d.PR = board.Classify(d.PR, time.Now(), staleDays)
				progressMu.Lock()
				results[i] = d.PR
				completed++
				emit(Progress{Stage: "Refreshing required checks", PR: &d.PR, Completed: completed, Total: len(items)})
				progressMu.Unlock()
			}
		})
	}
enqueue:
	for i := range items {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break enqueue
		}
	}
	close(jobs)
	wg.Wait()
	if ctx.Err() != nil {
		return Snapshot{}, ctx.Err()
	}
	now := time.Now()
	problems := 0
	active := make([]board.PR, 0, len(results))
	for _, result := range results {
		if result.Archived {
			continue
		}
		result = board.Classify(result, now, staleDays)
		if result.CI.State == "unknown" || result.ReviewError != "" {
			problems++
		}
		active = append(active, result)
	}
	board.Sort(active)
	return Snapshot{Org: org, Author: author, FetchedAt: now, Problems: problems, PRs: active}, nil
}
