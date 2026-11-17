// Package demo provides synthetic data for trying the UI without GitHub.
package demo

import (
	"fmt"
	"time"

	"github.com/dkarter/prboard/internal/board"
	"github.com/dkarter/prboard/internal/github"
)

func Snapshot(org string, staleDays int) github.Snapshot {
	now := time.Now()
	titles := []string{
		"Fix websocket reconnect backoff",
		"Publish signed release artifacts",
		"Add tenant-aware inventory filters",
		"Reduce query latency in device search",
		"Add migration rollback guards",
		"Refresh authentication session handling",
		"Ship preview environment support",
		"Generate domain API delegates",
		"Upgrade worker runtime",
		"Make package deployments resumable",
		"Expose scheduler metadata",
		"Improve command palette navigation",
	}
	prs := make([]board.PR, len(titles))
	for i, title := range titles {
		repo := org + "/connect"
		if i%3 == 1 {
			repo = org + "/platform"
		}
		prs[i] = board.PR{
			Repo: repo, Number: 420 + i, Title: title,
			URL:       fmt.Sprintf("https://github.com/%s/pull/%d", repo, 420+i),
			UpdatedAt: now.Add(-time.Duration(i*3) * time.Hour),
			Mergeable: "MERGEABLE", MergeState: "CLEAN", ReviewDecision: "APPROVED",
			Reviews: []board.Review{{Login: "coderabbitai", Bot: true, State: "APPROVED"}},
			CI: board.Summarize([]board.Check{
				{Name: "Test", State: "pass"}, {Name: "Lint", State: "pass"},
			}, ""),
		}
	}
	prs[0].Reviews = append(prs[0].Reviews, board.Review{Login: "alex", State: "APPROVED"})
	prs[1].Reviews = append(prs[1].Reviews, board.Review{Login: "sam", State: "APPROVED"})
	prs[2].ReviewDecision = "REVIEW_REQUIRED"
	prs[3].Reviews[0].State = "CHANGES_REQUESTED"
	prs[3].ReviewDecision, prs[3].MergeState = "CHANGES_REQUESTED", "BLOCKED"
	prs[4].CI = board.Summarize([]board.Check{{Name: "Test", State: "fail"}}, "")
	prs[5].Mergeable, prs[5].MergeState = "CONFLICTING", "DIRTY"
	prs[6].Reviews, prs[6].ReviewDecision = nil, "REVIEW_REQUIRED"
	for i := 7; i < len(prs); i++ {
		prs[i].Draft = true
	}
	prs[8].CI = board.Summarize([]board.Check{{Name: "Build", State: "pending"}}, "")
	prs[9].Reviews[0].State = "CHANGES_REQUESTED"
	for i := 10; i < len(prs); i++ {
		prs[i].UpdatedAt = now.Add(-time.Duration(staleDays+10+i) * 24 * time.Hour)
		prs[i].Reviews = nil
	}
	for i := range prs {
		prs[i] = board.Classify(prs[i], now, staleDays)
	}
	return github.Snapshot{Org: org, Author: "you", FetchedAt: now, PRs: prs}
}
