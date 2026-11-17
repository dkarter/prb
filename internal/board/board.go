// Package board contains GitHub-independent triage rules.
package board

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

type Column string

const (
	Ready    Column = "Ready to merge"
	Human    Column = "Human review"
	Changes  Column = "Changes requested"
	Blocked  Column = "Blocked"
	Awaiting Column = "Awaiting review"
	Recent   Column = "Draft · recent"
	Old      Column = "Draft · old"
)

var Columns = []Column{Ready, Human, Changes, Blocked, Awaiting, Recent, Old}

type Review struct {
	Login string `json:"login"`
	Bot   bool   `json:"bot"`
	State string `json:"state"`
}

type Check struct {
	Name  string `json:"name"`
	State string `json:"state"` // pass, fail, pending, missing, unknown
	URL   string `json:"url,omitempty"`
}

type CI struct {
	State  string  `json:"state"` // pass, fail, pending, missing, none, unknown
	Checks []Check `json:"checks"`
	Error  string  `json:"error,omitempty"`
	Source string  `json:"source,omitempty"` // head or test merge commit
	Commit string  `json:"commit,omitempty"`
}

func Summarize(checks []Check, err string) CI {
	ci := CI{State: "none", Checks: checks, Error: err}
	if ci.Checks == nil {
		ci.Checks = []Check{}
	}
	if err != "" {
		ci.State = "unknown"
		return ci
	}
	// Unknown must never look green, even when other checks have passed.
	for _, state := range []string{"unknown", "fail", "missing", "pending", "pass"} {
		for _, check := range checks {
			if check.State == state {
				ci.State = state
				return ci
			}
		}
	}
	return ci
}

func (ci CI) Label() string {
	passed := 0
	for _, c := range ci.Checks {
		if c.State == "pass" {
			passed++
		}
	}
	switch ci.State {
	case "none":
		return "CI — not required"
	case "unknown":
		return "CI ? unknown"
	case "pass":
		return fmt.Sprintf("CI ✓ %d/%d", passed, len(ci.Checks))
	case "fail":
		return fmt.Sprintf("CI ✗ %d/%d", passed, len(ci.Checks))
	case "missing":
		return fmt.Sprintf("CI ! missing · %d/%d", passed, len(ci.Checks))
	default:
		return fmt.Sprintf("CI ◷ %d/%d", passed, len(ci.Checks))
	}
}

type PR struct {
	Repo           string    `json:"repo"`
	Archived       bool      `json:"repository_archived"`
	Number         int       `json:"number"`
	Title          string    `json:"title"`
	URL            string    `json:"url"`
	Draft          bool      `json:"draft"`
	UpdatedAt      time.Time `json:"updated_at"`
	Mergeable      string    `json:"mergeable"`
	MergeState     string    `json:"merge_state"`
	ReviewDecision string    `json:"review_decision"`
	Reviews        []Review  `json:"reviews"`
	ReviewError    string    `json:"review_error,omitempty"`
	CI             CI        `json:"ci"`
	HeadOID        string    `json:"head_oid,omitempty"`
	CheckedAt      time.Time `json:"checked_at,omitempty"`
	Refreshing     bool      `json:"-"`
	Column         Column    `json:"column"`
	Blockers       []string  `json:"blockers"`
}

func (p PR) ID() string { return fmt.Sprintf("%s#%d", p.Repo, p.Number) }

func (p PR) Approvals() (humans, bots int) {
	for _, r := range p.Reviews {
		if r.State == "APPROVED" {
			if r.Bot {
				bots++
			} else {
				humans++
			}
		}
	}
	return
}

func (p PR) Rabbit() string {
	for _, r := range p.Reviews {
		if strings.EqualFold(strings.TrimSuffix(r.Login, "[bot]"), "coderabbitai") {
			return r.State
		}
	}
	return ""
}

// Classify uses exclusive columns. PRs needing human review take precedence
// over draft status; CI blockers remain visible without hiding review work.
func Classify(p PR, now time.Time, staleDays int) PR {
	p.Blockers = []string{}
	requested := false
	for _, r := range p.Reviews {
		if r.State == "CHANGES_REQUESTED" {
			requested = true
			p.Blockers = append(p.Blockers, "Changes requested by "+r.Login)
		}
	}
	if p.ReviewError != "" {
		p.Blockers = append(p.Blockers, "Reviews unavailable: "+p.ReviewError)
	}
	switch p.Mergeable {
	case "CONFLICTING":
		p.Blockers = append(p.Blockers, "Merge conflicts")
	case "UNKNOWN", "":
		p.Blockers = append(p.Blockers, "Mergeability not yet known")
	}
	if p.MergeState != "CLEAN" && p.MergeState != "" {
		p.Blockers = append(p.Blockers, "GitHub merge state: "+strings.ToLower(p.MergeState))
	}
	if p.ReviewDecision == "REVIEW_REQUIRED" {
		p.Blockers = append(p.Blockers, "GitHub requires another review")
	}
	if p.ReviewDecision == "CHANGES_REQUESTED" && !requested {
		requested = true
		p.Blockers = append(p.Blockers, "GitHub reports changes requested")
	}
	if p.CI.State != "pass" && p.CI.State != "none" {
		p.Blockers = append(p.Blockers, "Required CI: "+p.CI.State)
	}
	humans, bots := p.Approvals()
	switch {
	case p.Rabbit() == "APPROVED" && humans == 0 && !requested &&
		p.ReviewError == "" && p.Mergeable == "MERGEABLE":
		p.Column = Human
	case p.Draft:
		p.Column = Recent
		if p.UpdatedAt.Before(now.Add(-time.Duration(staleDays) * 24 * time.Hour)) {
			p.Column = Old
		}
	case requested:
		p.Column = Changes
	case p.ReviewError != "", p.Mergeable != "MERGEABLE",
		p.CI.State != "pass" && p.CI.State != "none":
		p.Column = Blocked
	case humans > 0 && humans+bots >= 2:
		p.Column = Blocked
		if p.MergeState == "CLEAN" && p.ReviewDecision != "REVIEW_REQUIRED" {
			p.Column = Ready
		}
	default:
		p.Column = Awaiting
	}
	return p
}

func Sort(prs []PR) {
	sort.SliceStable(prs, func(i, j int) bool {
		if prs[i].UpdatedAt.Equal(prs[j].UpdatedAt) {
			return prs[i].ID() < prs[j].ID()
		}
		return prs[i].UpdatedAt.After(prs[j].UpdatedAt)
	})
}
