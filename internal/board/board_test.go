package board

import (
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	approved := []Review{
		{Login: "coderabbitai", Bot: true, State: "APPROVED"},
		{Login: "alice", State: "APPROVED"},
	}
	tests := []struct {
		name   string
		change func(*PR)
		want   Column
	}{
		{"ready", func(p *PR) {}, Ready},
		{"two humans", func(p *PR) {
			p.Reviews = []Review{{Login: "alice", State: "APPROVED"}, {Login: "bob", State: "APPROVED"}}
		}, Ready},
		{"two bots are not human review", func(p *PR) {
			p.Reviews = []Review{{Login: "coderabbitai", Bot: true, State: "APPROVED"}, {Login: "bot", Bot: true, State: "APPROVED"}}
		}, Human},
		{"one human needed", func(p *PR) { p.Reviews = approved[:1] }, Human},
		{"draft ready for human review", func(p *PR) {
			p.Draft = true
			p.Reviews = approved[:1]
		}, Human},
		{"old draft ready for human review", func(p *PR) {
			p.Draft = true
			p.UpdatedAt = now.Add(-30 * 24 * time.Hour)
			p.Reviews = approved[:1]
		}, Human},
		{"failed CI does not hide human review", func(p *PR) {
			p.Draft = true
			p.CI.State = "fail"
			p.Reviews = approved[:1]
		}, Human},
		{"conflicted draft stays draft", func(p *PR) {
			p.Draft = true
			p.Mergeable = "CONFLICTING"
			p.Reviews = approved[:1]
		}, Recent},
		{"rabbit bot suffix", func(p *PR) {
			p.Reviews = []Review{{Login: "coderabbitai[bot]", Bot: true, State: "APPROVED"}}
		}, Human},
		{"no review", func(p *PR) { p.Reviews = nil }, Awaiting},
		{"one human only", func(p *PR) { p.Reviews = approved[1:] }, Awaiting},
		{"dismissed human", func(p *PR) {
			p.Reviews = []Review{approved[0], {Login: "alice", State: "DISMISSED"}}
		}, Human},
		{"rabbit changes", func(p *PR) {
			p.Reviews = []Review{{Login: "coderabbitai", Bot: true, State: "CHANGES_REQUESTED"}}
		}, Changes},
		{"human changes", func(p *PR) {
			p.Reviews = []Review{approved[0], {Login: "alice", State: "CHANGES_REQUESTED"}}
		}, Changes},
		{"github changes", func(p *PR) { p.ReviewDecision = "CHANGES_REQUESTED" }, Changes},
		{"conflicts", func(p *PR) { p.Mergeable = "CONFLICTING" }, Blocked},
		{"unknown mergeability", func(p *PR) { p.Mergeable = "UNKNOWN" }, Blocked},
		{"github blocked", func(p *PR) { p.MergeState = "BLOCKED" }, Blocked},
		{"behind", func(p *PR) { p.MergeState = "BEHIND" }, Blocked},
		{"required review despite two approvals", func(p *PR) { p.ReviewDecision = "REVIEW_REQUIRED" }, Blocked},
		{"failed CI", func(p *PR) { p.CI.State = "fail" }, Blocked},
		{"missing CI", func(p *PR) { p.CI.State = "missing" }, Blocked},
		{"pending CI", func(p *PR) { p.CI.State = "pending" }, Blocked},
		{"unknown CI", func(p *PR) { p.CI.State = "unknown" }, Blocked},
		{"no required checks", func(p *PR) { p.CI.State = "none" }, Ready},
		{"incomplete reviews", func(p *PR) { p.ReviewError = "rate limited" }, Blocked},
		{"recent draft", func(p *PR) { p.Draft = true }, Recent},
		{"old draft", func(p *PR) {
			p.Draft = true
			p.UpdatedAt = now.Add(-15 * 24 * time.Hour)
		}, Old},
		{"cutoff is recent", func(p *PR) {
			p.Draft = true
			p.UpdatedAt = now.Add(-14 * 24 * time.Hour)
		}, Recent},
		{"draft takes precedence over changes", func(p *PR) {
			p.Draft = true
			p.ReviewDecision = "CHANGES_REQUESTED"
		}, Recent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := PR{
				UpdatedAt: now, Mergeable: "MERGEABLE", MergeState: "CLEAN",
				ReviewDecision: "APPROVED", Reviews: approved, CI: CI{State: "pass"},
			}
			tt.change(&p)
			got := Classify(p, now, 14)
			if got.Column != tt.want {
				t.Fatalf("got %q, want %q; blockers: %v", got.Column, tt.want, got.Blockers)
			}
			if got.Column == Blocked && len(got.Blockers) == 0 {
				t.Fatal("blocked PR has no explanation")
			}
		})
	}
}

func TestSummarize(t *testing.T) {
	for _, tt := range []struct {
		states []string
		err    string
		want   string
	}{
		{nil, "", "none"},
		{[]string{"pass", "pass"}, "", "pass"},
		{[]string{"pass", "fail"}, "", "fail"},
		{[]string{"pass", "pending"}, "", "pending"},
		{[]string{"missing", "pending"}, "", "missing"},
		{[]string{"unknown", "pass"}, "", "unknown"},
		{[]string{"pass"}, "forbidden", "unknown"},
	} {
		var checks []Check
		for _, state := range tt.states {
			checks = append(checks, Check{State: state})
		}
		if got := Summarize(checks, tt.err); got.State != tt.want {
			t.Errorf("%v / %q: got %s, want %s", tt.states, tt.err, got.State, tt.want)
		}
	}
}
