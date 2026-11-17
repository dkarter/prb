package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/dkarter/prboard/internal/board"
	"github.com/dkarter/prboard/internal/config"
	"github.com/dkarter/prboard/internal/demo"
	"github.com/dkarter/prboard/internal/dispatch"
	"github.com/dkarter/prboard/internal/github"
)

func testModel() Model {
	cfg := config.Config{Org: "example", Demo: true, StaleDays: 14, Interval: "60s", Period: time.Minute}
	m := New(context.Background(), cfg, func(context.Context, string, github.Snapshot, func(github.Progress)) (github.Snapshot, error) {
		return demo.Snapshot("example", 14), nil
	})
	m.snapshot = demo.Snapshot("example", 14)
	m.loading = false
	return m
}

func key(s string) tea.KeyPressMsg {
	if strings.HasPrefix(s, "ctrl+") {
		return tea.KeyPressMsg{Code: rune(s[len(s)-1]), Mod: tea.ModCtrl}
	}
	if s == "esc" {
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	if s == "enter" {
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	}
	return tea.KeyPressMsg{Code: rune(s[0]), Text: s}
}

func send(m Model, msg tea.Msg) Model {
	result, _ := m.Update(msg)
	return result.(Model)
}

func TestNavigationAndDetails(t *testing.T) {
	m := testModel()
	if m.current() == nil || m.current().Column != board.Ready {
		t.Fatal("expected first ready card")
	}
	m = send(m, key("j"))
	if m.selected[0] != 1 {
		t.Fatal("j did not move down")
	}
	m = send(m, key("l"))
	if m.column != 1 || m.current().Column != board.Human {
		t.Fatal("l did not move to human review")
	}
	m = send(m, key("7"))
	if m.column != 6 {
		t.Fatal("numeric column shortcut failed")
	}
	m = send(m, key("enter"))
	if !m.detail || !strings.Contains(m.viewport.GetContent(), "REQUIRED CHECKS ONLY") {
		t.Fatal("details missing required CI")
	}
	m = send(m, key("esc"))
	if m.detail {
		t.Fatal("escape did not close details")
	}
}

func TestRefreshPreservesSelectionAcrossColumns(t *testing.T) {
	m := testModel()
	m.selected[0] = 1
	id := m.current().ID()
	next := demo.Snapshot("example", 14)
	for i := range next.PRs {
		if next.PRs[i].ID() == id {
			next.PRs[i].Column = board.Blocked
		}
	}
	m = send(m, loaded{snapshot: next})
	if m.current() == nil || m.current().ID() != id || m.column != 3 {
		t.Fatal("refresh lost selected PR")
	}
}

func TestFailureRetainsSnapshotAndShowsStale(t *testing.T) {
	m := testModel()
	count := len(m.snapshot.PRs)
	m = send(m, loaded{err: errors.New("GitHub unavailable")})
	if len(m.snapshot.PRs) != count || !strings.Contains(m.View().Content, "STALE") {
		t.Fatal("failure discarded board or hid stale warning")
	}
	for _, pr := range m.snapshot.PRs {
		if pr.Refreshing {
			t.Fatal("failed refresh left a card spinning")
		}
	}
}

func TestRefreshDoesNotOverlap(t *testing.T) {
	m := testModel()
	m.loading = true
	if cmd := m.refresh(); cmd != nil {
		t.Fatal("started an overlapping refresh")
	}
	m.loading = false
	if cmd := m.refresh(); cmd == nil || !m.loading {
		t.Fatal("did not start idle refresh")
	}
}

func TestRefreshBackoffAndSupersededTimers(t *testing.T) {
	m := testModel()
	m = send(m, loaded{err: errors.New("offline")})
	if m.retryDelay() != 2*time.Minute {
		t.Fatalf("first failure did not back off: %v", m.retryDelay())
	}
	m = send(m, loaded{err: errors.New("offline")})
	if m.retryDelay() != 4*time.Minute {
		t.Fatalf("second failure did not back off: %v", m.retryDelay())
	}
	m.config.Period = time.Hour
	if m.retryDelay() < m.config.Period {
		t.Fatal("backoff must never shorten the configured interval")
	}
	m.loading = false
	oldGeneration := m.generation
	m.refresh()
	m = send(m, loaded{snapshot: m.snapshot})
	if m.failures != 0 {
		t.Fatal("successful refresh did not reset backoff")
	}
	updated, cmd := m.Update(refreshTick{generation: oldGeneration})
	if updated.(Model).loading || cmd != nil {
		t.Fatal("a superseded timer started a refresh")
	}
	partial := m.snapshot
	partial.Problems = 3
	m = send(m, loaded{snapshot: partial})
	m = send(m, loaded{snapshot: partial})
	if m.failures != 2 || !strings.Contains(m.View().Content, "PARTIAL") {
		t.Fatal("partial API failures must be visible and back off")
	}
}

func TestFilterAndClear(t *testing.T) {
	m := testModel()
	m = send(m, key("/"))
	m = send(m, key("4"))
	m = send(m, key("2"))
	m = send(m, key("0"))
	if len(m.cards(0)) != 1 || m.cards(0)[0].Number != 420 {
		t.Fatal("filter did not match PR number")
	}
	m = send(m, key("enter"))
	if m.filtering || m.search.Value() != "420" {
		t.Fatal("enter should keep the filter")
	}
	m = send(m, key("esc"))
	if m.search.Value() != "" {
		t.Fatal("escape should clear filter")
	}
}

func TestFramesFitTerminal(t *testing.T) {
	for _, size := range [][2]int{{160, 48}, {100, 32}, {80, 24}, {40, 16}, {10, 5}, {1, 1}} {
		m := testModel()
		m = send(m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, mode := range []string{"board", "details", "help", "filter", "organization", "editor"} {
			switch mode {
			case "details":
				m = send(m, key("enter"))
			case "help":
				m.detail = false
				m.help = true
			case "filter":
				m.help = false
				m.filtering = true
			case "organization":
				m.filtering = false
				m.pickingOrg = true
			case "editor":
				m.pickingOrg = false
				m.compose()
			}
			frame := m.View().Content
			lines := strings.Split(frame, "\n")
			if len(lines) > size[1] {
				t.Fatalf("%v %s: %d rows exceed height", size, mode, len(lines))
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > size[0] {
					t.Fatalf("%v %s: line exceeds width: %q", size, mode, line)
				}
			}
		}
	}
}

func TestCardsHaveStableDimensions(t *testing.T) {
	m := testModel()
	for _, width := range []int{32, 34, 40, 50} {
		for _, p := range m.snapshot.PRs {
			card := m.card(p, width, true)
			if w, h := lipgloss.Size(card); w != width || h != 8 {
				t.Fatalf("width %d PR %s: got %dx%d, want %dx8", width, p.ID(), w, h, width)
			}
		}
	}
}

func TestResizeKeepsSelectedCardVisible(t *testing.T) {
	m := testModel()
	m = send(m, tea.WindowSizeMsg{Width: 100, Height: 60})
	m.column = 5
	m.selected[5] = len(m.cards(5)) - 1
	m = send(m, tea.WindowSizeMsg{Width: 100, Height: 24})
	if m.selected[5] < m.offset[5] || m.selected[5] >= m.offset[5]+m.slots() {
		t.Fatal("resizing hid the selected card")
	}
}

func TestRemoteTextCannotControlTerminal(t *testing.T) {
	for _, input := range []string{
		"\x1b[31mred\x1b[0m",
		"\x1b]52;c;c2VjcmV0\a clipboard",
		"\x1b]8;;https://evil.invalid\a link\x1b]8;;\a",
		"title\nnewline\rreturn\t tab",
	} {
		got := clean(input)
		if strings.ContainsAny(got, "\x1b\a\n\r\t") {
			t.Fatalf("unsafe terminal content: %q", got)
		}
	}
}

func TestCachedCardsAreVisibleBeforeAnyFetch(t *testing.T) {
	cfg := config.Config{Org: "example", StaleDays: 14, Interval: "60s", Period: time.Minute}
	m := New(context.Background(), cfg, func(context.Context, string, github.Snapshot, func(github.Progress)) (github.Snapshot, error) {
		t.Fatal("startup rendering should not wait for GitHub")
		return github.Snapshot{}, nil
	}, Options{Initial: demo.Snapshot("example", 14)})
	defer m.cancel()
	if len(m.snapshot.PRs) == 0 || !strings.Contains(m.View().Content, "CACHED") {
		t.Fatal("cached cards should be present before Init")
	}
	if m.options.Initial.Org != "" {
		t.Fatal("startup snapshot retained twice")
	}
}

func TestOrganizationPickerAndLateResults(t *testing.T) {
	cfg := config.Config{StaleDays: 14, Interval: "60s", Period: time.Minute}
	selected := ""
	m := New(context.Background(), cfg, nil, Options{Select: func(ctx context.Context, org string) (github.Snapshot, error) {
		selected = org
		return demo.Snapshot(org, 14), nil
	}})
	if !m.pickingOrg || m.loading {
		t.Fatal("first launch should open the organization picker, not fetch every org")
	}
	m = send(m, organizationsLoaded{names: []string{"other", "work"}})
	m.orgInput.SetValue("work")
	before := m.generation
	updated, cmd := m.Update(key("enter"))
	m = updated.(Model)
	m = send(m, cmd())
	defer m.cancel()
	if selected != "work" || m.config.Org != "work" || m.pickingOrg || !m.loading {
		t.Fatal("organization selection did not restore and refresh")
	}
	count := len(m.snapshot.PRs)
	foreign := demo.Snapshot("other", 14)
	m = send(m, streamed{streamStarted: streamStarted{generation: before}, value: github.Progress{Snapshot: &foreign}})
	if m.snapshot.Org != "work" || len(m.snapshot.PRs) != count {
		t.Fatal("late previous-org response replaced the new board")
	}
}

func TestProgressStreamAndTimeout(t *testing.T) {
	m := testModel()
	m.fetch = func(ctx context.Context, org string, previous github.Snapshot, emit func(github.Progress)) (github.Snapshot, error) {
		next := demo.Snapshot(org, 14)
		initial := next
		initial.PRs = append([]board.PR{}, next.PRs...)
		emit(github.Progress{Stage: "Discovered", Snapshot: &initial, Total: len(next.PRs)})
		pr := next.PRs[0]
		pr.Title = "Fresh title"
		emit(github.Progress{PR: &pr, Completed: 1, Total: len(next.PRs)})
		next.PRs[0] = pr
		return next, nil
	}
	m.beginRefresh()
	model, cmd := m.Update(m.load()())
	m = model.(Model)
	sawProgress := false
	for i := 0; i < 4 && m.loading; i++ {
		msg := cmd()
		model, cmd = m.Update(msg)
		m = model.(Model)
		if m.completed == 1 {
			sawProgress = true
		}
	}
	if m.loading || !sawProgress || m.snapshot.PRs[0].Title != "Fresh title" {
		t.Fatal("stream did not apply partial updates and finish")
	}
	m.fetch = func(ctx context.Context, _ string, _ github.Snapshot, _ func(github.Progress)) (github.Snapshot, error) {
		<-ctx.Done()
		return github.Snapshot{}, ctx.Err()
	}
	m.beginRefresh()
	model, cmd = m.Update(m.load()())
	m = model.(Model)
	m.cancel()
	m = send(m, cmd())
	if m.loading || !m.stale || m.lastError == "" {
		t.Fatal("cancelled refresh left the board stuck")
	}
}

func TestInstructionEditorRequiresExplicitSendAndKeepsFailure(t *testing.T) {
	m := testModel()
	m.config.Demo = false
	calls := 0
	var sentPR board.PR
	var sentPrompt string
	fail := true
	m.options.Send = func(ctx context.Context, pr board.PR, prompt string) (dispatch.Result, error) {
		calls++
		sentPR, sentPrompt = pr, prompt
		if fail {
			return dispatch.Result{}, errors.New("busy agent")
		}
		return dispatch.Result{Agent: "prboard-test", Workspace: "w2"}, nil
	}
	id := m.current().ID()
	m = send(m, key("a"))
	if !m.composing || calls != 0 {
		t.Fatal("opening editor must not send work")
	}
	prompt := "Fix the required checks.\nDo not change unrelated files."
	m.editor.SetValue(prompt)
	m.column = 1 // Simulate focus/card movement while a refresh arrives.
	model, cmd := m.Update(key("ctrl+s"))
	m = model.(Model)
	m = send(m, tea.PasteMsg{Content: "unsent text"})
	if m.editor.Value() != prompt {
		t.Fatal("paste changed the editor during submission")
	}
	m = send(m, cmd())
	if calls != 1 || sentPR.ID() != id || sentPrompt != prompt || !m.composing || m.editor.Value() != prompt {
		t.Fatal("prompt was lost or sent to a different card")
	}
	if m.sendError == "" {
		t.Fatal("handoff error was hidden")
	}
	fail = false
	model, cmd = m.Update(key("ctrl+s"))
	m = model.(Model)
	m = send(m, cmd())
	if m.composing || calls != 2 || m.prompts[id] != "" {
		t.Fatal("successful handoff should close the editor and clear its saved draft")
	}
}

func TestOrganizationPickerDoesNotReplaceTypedNameOrOverlapRequests(t *testing.T) {
	m := testModel()
	m.orgLoading = true
	updated, _ := m.Update(key("O"))
	m = updated.(Model)
	if !m.pickingOrg {
		t.Fatal("picker did not open")
	}
	m.orgs = []string{"work-tools"}
	m.orgInput.SetValue("work")
	updated, _ = m.Update(key("enter"))
	m = updated.(Model)
	if m.config.Org != "work" {
		t.Fatal("a substring suggestion replaced an explicitly typed org")
	}
}

func TestHelpCanScrollAtNormalTerminalHeight(t *testing.T) {
	m := testModel()
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = send(m, key("?"))
	if !m.help || m.viewport.TotalLineCount() <= m.viewport.Height() {
		t.Fatal("expected long help in a scrollable viewport")
	}
	for range 30 {
		m = send(m, key("j"))
	}
	if m.viewport.YOffset() == 0 || !strings.Contains(m.viewport.View(), "Ctrl-S") {
		t.Fatal("bottom of help is unreachable")
	}
}

func TestQuitCancelsInFlightCommandsBeforeProgramShutdown(t *testing.T) {
	m := testModel()
	m.beginRefresh()
	_, cmd := m.Update(key("q"))
	if cmd == nil || m.ctx.Err() == nil || m.runCtx.Err() == nil {
		t.Fatal("quit must cancel refresh and picker commands before Bubble Tea waits for them")
	}
}
