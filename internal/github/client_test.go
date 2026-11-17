package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dkarter/prboard/internal/board"
)

func checkRun(name, conclusion string, required bool, id int) contextNode {
	n := contextNode{
		Type: "CheckRun", Name: name, Status: "COMPLETED", Conclusion: conclusion,
		IsRequired: required, DatabaseID: id, StartedAt: time.Unix(int64(id), 0),
	}
	n.CheckSuite = &struct{ App *struct{ DatabaseID int } }{App: &struct{ DatabaseID int }{DatabaseID: 1}}
	return n
}

func TestRequiredCI(t *testing.T) {
	pass := checkRun("Test", "SUCCESS", true, 2)
	fail := checkRun("Test", "FAILURE", true, 1)
	optional := checkRun("Optional", "FAILURE", false, 1)
	queued := checkRun("Test", "", true, 3)
	queued.Status, queued.StartedAt = "QUEUED", time.Time{}
	app := 2
	for _, tt := range []struct {
		name     string
		nodes    []contextNode
		required []requirement
		err      string
		state    string
		count    int
	}{
		{"only required", []contextNode{pass, optional}, nil, "", "pass", 1},
		{"all optional", []contextNode{optional}, nil, "", "none", 0},
		{"latest successful rerun", []contextNode{fail, pass}, nil, "", "pass", 1},
		{"latest failure", []contextNode{pass, checkRun("Test", "FAILURE", true, 3)}, nil, "", "fail", 1},
		{"queued retry supersedes success", []contextNode{pass, queued}, nil, "", "pending", 1},
		{"unreported check", nil, []requirement{{Name: "Build"}}, "", "missing", 1},
		{"rule makes optional required", []contextNode{optional}, []requirement{{Name: "Optional"}}, "", "fail", 1},
		{"wrong app is not enough", []contextNode{pass}, []requirement{{Name: "Test", App: &app}}, "", "missing", 2},
		{"unknown rules never green", []contextNode{pass}, nil, "forbidden", "unknown", 1},
		{"deduplicate missing", nil, []requirement{{Name: "Build"}, {Name: "Build"}}, "", "missing", 1},
		{"skipped required passes", []contextNode{checkRun("Test", "SKIPPED", true, 1)}, nil, "", "pass", 1},
		{"neutral required passes", []contextNode{checkRun("Test", "NEUTRAL", true, 1)}, nil, "", "pass", 1},
		{"cancelled required fails", []contextNode{checkRun("Test", "CANCELLED", true, 1)}, nil, "", "fail", 1},
		{"unknown conclusion", []contextNode{checkRun("Test", "NEW_VALUE", true, 1)}, nil, "", "unknown", 1},
		{"status context required", []contextNode{{Type: "StatusContext", Context: "Legacy", State: "PENDING", IsRequired: true}}, nil, "", "pending", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := requiredCI(tt.nodes, tt.required, tt.err)
			if got.State != tt.state || len(got.Checks) != tt.count {
				t.Fatalf("got %+v, want state=%s checks=%d", got, tt.state, tt.count)
			}
		})
	}
}

func envelope(data any) []byte {
	b, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		panic(err)
	}
	return b
}

func variable(args []string, name string) string {
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, name+"="); ok {
			return value
		}
	}
	return ""
}

func discoveryNode(i int, org string) map[string]any {
	return map[string]any{
		"id": fmt.Sprintf("PR_%d", i), "number": i, "title": "Synthetic PR",
		"repository":  map[string]any{"nameWithOwner": org + "/app"},
		"baseRefName": "main", "updatedAt": "2026-11-16T12:00:00Z",
		"mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN",
		"latestOpinionatedReviews": map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}},
	}
}

func searchResult(nodes []any, next bool, cursor string) []byte {
	return envelope(map[string]any{"search": map[string]any{
		"issueCount": 2, "nodes": nodes,
		"pageInfo": map[string]any{"hasNextPage": next, "endCursor": cursor},
	}})
}

func TestDiscoverPaginatesAndScopes(t *testing.T) {
	calls := 0
	c := &Client{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		calls++
		if variable(args, "search") != "is:pr is:open archived:false org:work author:alice sort:updated-desc" {
			t.Fatal("organization/author missing from search", args)
		}
		if calls == 1 {
			return searchResult([]any{discoveryNode(1, "work")}, true, "page2"), nil
		}
		if variable(args, "cursor") != "page2" {
			t.Fatal("cursor was not passed")
		}
		return searchResult([]any{discoveryNode(2, "work")}, false, ""), nil
	}}
	got, err := c.discover(context.Background(), "work", "alice")
	if err != nil || len(got) != 2 || calls != 2 {
		t.Fatalf("got %v, err %v, calls %d", got, err, calls)
	}
	c.Run = func(context.Context, ...string) ([]byte, error) {
		return searchResult([]any{discoveryNode(3, "personal")}, false, ""), nil
	}
	if _, err := c.discover(context.Background(), "work", "alice"); err == nil {
		t.Fatal("out-of-scope PR accepted")
	}
}

func TestGraphQLPartialErrors(t *testing.T) {
	c := &Client{Run: func(context.Context, ...string) ([]byte, error) {
		return []byte(`{"data":{"search":{}},"errors":[{"message":"rate limited"}]}`), nil
	}}
	var dst any
	if err := c.graphql(context.Background(), "query {}", nil, &dst); err == nil {
		t.Fatal("partial GraphQL error ignored")
	}
}

func TestRulesUsesAllPages(t *testing.T) {
	c := &Client{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		for _, flag := range []string{"--paginate", "--slurp", "per_page=100", "feature%2Fbase"} {
			if !strings.Contains(joined, flag) {
				t.Fatalf("missing %s in %v", flag, args)
			}
		}
		return []byte(`[[{"type":"deletion"}],[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Build","integration_id":7}]}}]]`), nil
	}}
	rules := c.rules(context.Background(), "work/app", "feature/base")
	if rules.Error != "" || len(rules.Required) != 1 || *rules.Required[0].App != 7 {
		t.Fatalf("lost later-page rule: %+v", rules)
	}
}

func TestFetchCachesBranchRulesAndMarksCheckErrors(t *testing.T) {
	var mu sync.Mutex
	ruleCalls := 0
	c := &Client{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		query := variable(args, "query")
		switch {
		case strings.Contains(query, "search(query"):
			return searchResult([]any{discoveryNode(1, "work"), discoveryNode(2, "work")}, false, ""), nil
		case len(args) > 1 && strings.HasPrefix(args[1], "repos/"):
			mu.Lock()
			ruleCalls++
			mu.Unlock()
			return []byte(`[[]]`), nil
		default:
			return nil, errors.New("check API unavailable")
		}
	}}
	got, err := c.Fetch(context.Background(), "work", "alice", 14, 2)
	if err != nil || len(got.PRs) != 2 || ruleCalls != 1 || got.Problems != 2 {
		t.Fatalf("got %+v, err %v, rules %d", got, err, ruleCalls)
	}
	for _, p := range got.PRs {
		if p.CI.State != "unknown" || p.Column != "Blocked" {
			t.Fatalf("check error was not visible: %+v", p)
		}
	}
}

func checkPage(next bool, cursor, oid string, nodes []any) []byte {
	return envelope(map[string]any{"node": map[string]any{
		"mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN", "headRefOid": oid,
		"commits": map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{
			"oid": oid, "statusCheckRollup": map[string]any{"contexts": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": next, "endCursor": cursor}, "nodes": nodes,
			}},
		}}}},
	}})
}

func TestChecksPaginationAndHeadChanges(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint(changed), func(t *testing.T) {
			calls := 0
			c := &Client{Run: func(ctx context.Context, args ...string) ([]byte, error) {
				calls++
				if calls == 1 {
					return checkPage(true, "next", "head", []any{
						map[string]any{"__typename": "CheckRun", "name": "Optional", "status": "COMPLETED", "conclusion": "FAILURE"},
					}), nil
				}
				if variable(args, "cursor") != "next" {
					t.Fatal("missing checks cursor")
				}
				head := "head"
				if changed {
					head = "new-head"
				}
				return checkPage(false, "", head, []any{
					map[string]any{"__typename": "CheckRun", "name": "Required", "status": "COMPLETED", "conclusion": "SUCCESS", "isRequired": true},
				}), nil
			}}
			d := discovered{ID: "pr"}
			got := c.checks(context.Background(), &d, branchRules{})
			want := "pass"
			if changed {
				want = "unknown"
			}
			if got.State != want {
				t.Fatalf("got %+v, want %s", got, want)
			}
		})
	}
}

func TestMoreReviewsKeepsOpinions(t *testing.T) {
	c := &Client{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		if !strings.Contains(variable(args, "query"), "latestOpinionatedReviews") {
			t.Fatal("must fetch opinions, not latest comments")
		}
		return envelope(map[string]any{"node": map[string]any{
			"latestOpinionatedReviews": map[string]any{
				"nodes": []any{map[string]any{
					"author": map[string]any{"login": "alice", "__typename": "User"}, "state": "APPROVED",
				}},
				"pageInfo": map[string]any{"hasNextPage": false},
			},
		}}), nil
	}}
	d := discovered{ID: "pr", ReviewsPage: pageInfo{HasNextPage: true, EndCursor: "next"}}
	c.moreReviews(context.Background(), &d)
	if len(d.PR.Reviews) != 1 || d.PR.Reviews[0].Login != "alice" || d.PR.ReviewError != "" {
		t.Fatalf("got %+v", d)
	}
}

func TestDiscoveryExcludesArchivedRepositories(t *testing.T) {
	archived := discoveryNode(2, "work")
	archived["repository"] = map[string]any{"nameWithOwner": "work/old", "isArchived": true}
	c := &Client{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		if !strings.Contains(variable(args, "search"), "archived:false") {
			t.Fatal("archived repositories must be excluded by the query")
		}
		return searchResult([]any{discoveryNode(1, "work"), archived}, false, ""), nil
	}}
	got, err := c.discover(context.Background(), "work", "alice")
	if err != nil || len(got) != 1 || got[0].PR.Number != 1 {
		t.Fatalf("archived repository included: %+v, %v", got, err)
	}
}

func TestProgressIsPublishedBeforeSlowEnrichment(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	discovered := make(chan Progress, 1)
	release := make(chan struct{})
	c := &Client{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		query := variable(args, "query")
		switch {
		case strings.Contains(query, "search(query"):
			node := discoveryNode(1, "work")
			node["headRefOid"] = "head"
			return searchResult([]any{node}, false, ""), nil
		case len(args) > 1 && strings.HasPrefix(args[1], "repos/"):
			select {
			case <-release:
				return []byte(`[[]]`), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			return checkPage(false, "", "head", nil), nil
		}
	}}
	done := make(chan error, 1)
	go func() {
		_, err := c.FetchProgress(ctx, "work", "alice", 14, 1, Snapshot{}, func(p Progress) {
			if p.Snapshot != nil {
				discovered <- p
			}
		})
		done <- err
	}()
	select {
	case p := <-discovered:
		if len(p.Snapshot.PRs) != 1 || !p.Snapshot.PRs[0].Refreshing {
			t.Fatal("initial cards were not published")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("discovery waited for enrichment")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestProgressRemovesArchivedWithoutMutatingPrevious(t *testing.T) {
	before := Snapshot{Org: "work", PRs: []board.PR{{Repo: "work/app", Number: 1}}}
	archived := before.PRs[0]
	archived.Archived = true
	after := ApplyProgress(before, Progress{PR: &archived})
	if len(after.PRs) != 0 || len(before.PRs) != 1 || before.PRs[0].Archived {
		t.Fatal("archival was not removed safely")
	}
}
func TestChecksUseTestMergeWhenItHasResults(t *testing.T) {
	for _, mergeHasChecks := range []bool{false, true} {
		t.Run(fmt.Sprint(mergeHasChecks), func(t *testing.T) {
			head := checkPage(false, "", "head", []any{
				map[string]any{"__typename": "CheckRun", "name": "Test", "status": "COMPLETED", "conclusion": "SUCCESS", "isRequired": true},
			})
			var response map[string]any
			if err := json.Unmarshal(head, &response); err != nil {
				t.Fatal(err)
			}
			merge := map[string]any{"oid": "merge", "statusCheckRollup": nil}
			if mergeHasChecks {
				merge["statusCheckRollup"] = map[string]any{"contexts": map[string]any{
					"checkRunCount": 1,
					"nodes": []any{map[string]any{
						"__typename": "CheckRun", "name": "Test", "status": "COMPLETED",
						"conclusion": "FAILURE", "isRequired": true,
					}},
					"pageInfo": map[string]any{"hasNextPage": false},
				}}
			}
			response["data"].(map[string]any)["node"].(map[string]any)["potentialMergeCommit"] = merge
			c := &Client{Run: func(context.Context, ...string) ([]byte, error) {
				return json.Marshal(response)
			}}
			d := discovered{ID: "pr"}
			got := c.checks(context.Background(), &d, branchRules{})
			if mergeHasChecks {
				if got.State != "fail" || got.Source != "test merge" || got.Commit != "merge" {
					t.Fatalf("merge checks ignored: %+v", got)
				}
			} else if got.State != "pass" || got.Source != "head" {
				t.Fatalf("head fallback failed: %+v", got)
			}
		})
	}
}
