package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/dkarter/prboard/internal/board"
	"github.com/dkarter/prboard/internal/config"
	"github.com/dkarter/prboard/internal/dispatch"
	"github.com/dkarter/prboard/internal/github"
)

type Fetcher func(context.Context, string, github.Snapshot, func(github.Progress)) (github.Snapshot, error)

type Options struct {
	Initial       github.Snapshot
	Notice        string
	Organizations func(context.Context) ([]string, error)
	Select        func(context.Context, string) (github.Snapshot, error)
	Send          func(context.Context, board.PR, string) (dispatch.Result, error)
}

type loaded struct {
	snapshot github.Snapshot
	err      error
}
type refreshTick struct{ generation int }
type browserResult struct{ err error }
type clockTick struct{ generation int }
type streamStarted struct {
	generation int
	updates    <-chan tea.Msg
	ctx        context.Context
}
type streamed struct {
	streamStarted
	value tea.Msg
}
type organizationsLoaded struct {
	names []string
	err   error
}
type organizationSelected struct {
	generation int
	snapshot   github.Snapshot
	err        error
}
type instructionSent struct {
	id     string
	result dispatch.Result
	err    error
}

type Model struct {
	ctx             context.Context
	shutdown        context.CancelFunc
	config          config.Config
	fetch           Fetcher
	snapshot        github.Snapshot
	width           int
	height          int
	column          int
	selected        [7]int
	offset          [7]int
	search          textinput.Model
	filtering       bool
	detail          bool
	detailID        string
	viewport        viewport.Model
	help            bool
	loading         bool
	failures        int
	generation      int
	stale           bool
	lastError       string
	notice          string
	options         Options
	runCtx          context.Context
	cancel          context.CancelFunc
	started         time.Time
	stage           string
	completed       int
	total           int
	cached          bool
	pickingOrg      bool
	orgInput        textinput.Model
	orgs            []string
	orgIndex        int
	orgListSelected bool
	orgLoading      bool
	orgError        string
	selecting       bool
	composing       bool
	promptPR        board.PR
	editor          textarea.Model
	prompts         map[string]string
	sending         bool
	sendError       string
}

func New(ctx context.Context, cfg config.Config, fetch Fetcher, options ...Options) Model {
	ctx, shutdown := context.WithCancel(ctx)
	input := textinput.New()
	input.Prompt = "/ "
	input.Placeholder = "Filter title, repository, PR number…"
	input.CharLimit = 200
	orgInput := textinput.New()
	orgInput.Prompt = "Organization: "
	orgInput.Placeholder = "Search or enter an organization name"
	orgInput.CharLimit = 100
	editor := textarea.New()
	editor.Placeholder = "What should OpenCode do for this PR?"
	editor.CharLimit = 32 * 1024
	editor.ShowLineNumbers = false
	editor.SetWidth(90)
	editor.SetHeight(16)
	m := Model{
		ctx: ctx, shutdown: shutdown, config: cfg, fetch: fetch, search: input,
		width: 100, height: 32, orgInput: orgInput,
		viewport: viewport.New(viewport.WithWidth(90), viewport.WithHeight(20)),
		editor:   editor, prompts: map[string]string{},
	}
	if len(options) > 0 {
		m.options = options[0]
		m.snapshot, m.notice = m.options.Initial, m.options.Notice
		m.options.Initial = github.Snapshot{}
		m.snapshot.PRs = append([]board.PR{}, m.snapshot.PRs...)
		m.cached = m.snapshot.Org != ""
	}
	if cfg.Org == "" {
		m.pickingOrg, m.orgLoading = true, true
		m.orgInput.Focus()
	} else {
		m.beginRefresh()
	}
	return m
}

func (m Model) load() tea.Cmd {
	return func() tea.Msg {
		updates := make(chan tea.Msg, 16)
		stream := streamStarted{generation: m.generation, updates: updates, ctx: m.runCtx}
		go func() {
			defer close(updates)
			publish := func(msg tea.Msg) {
				select {
				case updates <- msg:
				case <-m.runCtx.Done():
				}
			}
			snapshot, err := m.fetch(m.runCtx, m.config.Org, m.snapshot, func(p github.Progress) { publish(p) })
			publish(loaded{snapshot: snapshot, err: err})
		}()
		return stream
	}
}

func nextUpdate(stream streamStarted) tea.Cmd {
	return func() tea.Msg {
		select {
		case msg, ok := <-stream.updates:
			if !ok {
				msg = loaded{err: fmt.Errorf("refresh ended without a result")}
			}
			return streamed{streamStarted: stream, value: msg}
		case <-stream.ctx.Done():
			return streamed{streamStarted: stream, value: loaded{err: fmt.Errorf("refresh stopped: %w", stream.ctx.Err())}}
		}
	}
}

func (m Model) clock() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return clockTick{m.generation} })
}

func (m Model) retryDelay() time.Duration {
	delay := m.config.Period
	for range min(m.failures, 4) {
		delay = min(delay*2, max(m.config.Period, 15*time.Minute))
	}
	return delay
}

func (m Model) wait() tea.Cmd {
	return tea.Tick(m.retryDelay(), func(time.Time) tea.Msg { return refreshTick{m.generation} })
}

func (m Model) Init() tea.Cmd {
	if m.pickingOrg {
		return m.loadOrganizations()
	}
	return tea.Batch(m.load(), m.clock())
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(1, msg.Width), max(1, msg.Height)
		m.search.SetWidth(max(1, m.width-6))
		m.orgInput.SetWidth(max(1, m.width-18))
		m.editor.SetWidth(max(1, m.width-4))
		m.editor.SetHeight(max(1, m.height-15))
		m.resizeDetail()
		m.clamp()
	case streamStarted:
		if msg.generation != m.generation {
			return m, nil
		}
		return m, nextUpdate(msg)
	case streamed:
		if msg.generation != m.generation {
			return m, nil
		}
		if progress, ok := msg.value.(github.Progress); ok {
			m.applyProgress(progress)
			return m, nextUpdate(msg.streamStarted)
		}
		return m.Update(msg.value)
	case clockTick:
		if m.loading && msg.generation == m.generation {
			return m, m.clock()
		}
	case organizationsLoaded:
		m.orgLoading = false
		if msg.err != nil {
			m.orgError = clean(msg.err.Error()) + " · You can still enter a name."
		} else {
			m.orgs, m.orgError = msg.names, ""
		}
	case organizationSelected:
		if msg.generation != m.generation {
			return m, nil
		}
		m.selecting, m.pickingOrg = false, false
		m.orgInput.Blur()
		m.snapshot, m.cached = msg.snapshot, msg.snapshot.Org != ""
		if msg.err != nil {
			m.notice = "Could not restore/save selection: " + clean(msg.err.Error())
		}
		return m, m.refresh()
	case loaded:
		old := m.current()
		m.loading = false
		if m.cancel != nil {
			m.cancel()
		}
		if msg.err != nil {
			m.lastError = clean(msg.err.Error())
			m.failures++
			m.stale = true
		} else {
			m.snapshot = msg.snapshot
			m.cached = false
			m.lastError = ""
			m.stale = false
			if msg.snapshot.Problems > 0 {
				m.failures++
				m.lastError = fmt.Sprintf("%d PRs have unavailable review or required-CI data", msg.snapshot.Problems)
			} else {
				m.failures = 0
			}
			if old != nil {
				m.selectID(old.ID())
			}
			m.clamp()
			if m.detail {
				m.updateDetail()
			}
		}
		m.snapshot.PRs = append([]board.PR{}, m.snapshot.PRs...)
		for i := range m.snapshot.PRs {
			m.snapshot.PRs[i].Refreshing = false
		}
		return m, m.wait()
	case refreshTick:
		if msg.generation != m.generation {
			return m, nil
		}
		return m, m.refresh()
	case browserResult:
		if msg.err != nil {
			m.notice = "Could not open browser: " + clean(msg.err.Error())
		} else {
			m.notice = "Opened PR in browser"
		}
	case instructionSent:
		m.sending = false
		if msg.err != nil {
			m.sendError = clean(msg.err.Error())
			m.notice = "Agent handoff failed for " + msg.id + ": " + m.sendError
		} else {
			delete(m.prompts, msg.id)
			m.composing = false
			m.editor.Blur()
			m.notice = fmt.Sprintf("Sent %s → %s in %s", msg.id, msg.result.Agent, msg.result.Workspace)
		}
	case tea.KeyPressMsg:
		key := msg.String()
		if key == "ctrl+c" {
			m.shutdown()
			return m, tea.Quit
		}
		if m.pickingOrg {
			return m.updateOrganizationPicker(msg)
		}
		if m.composing {
			switch key {
			case "esc":
				m.prompts[m.promptPR.ID()] = m.editor.Value()
				m.composing = false
				m.editor.Blur()
				return m, nil
			case "ctrl+s":
				if m.sending {
					return m, nil
				}
				prompt := m.editor.Value()
				if strings.TrimSpace(prompt) == "" {
					m.sendError = "Write an instruction first."
					return m, nil
				}
				if m.config.Demo || m.options.Send == nil {
					m.sendError = "Agent handoff is unavailable in demo mode."
					return m, nil
				}
				m.prompts[m.promptPR.ID()] = prompt
				m.sending, m.sendError = true, ""
				pr, send := m.promptPR, m.options.Send
				return m, func() tea.Msg {
					result, err := send(m.ctx, pr, prompt)
					return instructionSent{id: pr.ID(), result: result, err: err}
				}
			default:
				if m.sending {
					return m, nil
				}
				var cmd tea.Cmd
				m.editor, cmd = m.editor.Update(msg)
				return m, cmd
			}
		}
		if m.help {
			if key == "?" || key == "esc" || key == "q" {
				m.help = false
				return m, nil
			}
			var cmd tea.Cmd
			m.viewport, cmd = m.viewport.Update(msg)
			return m, cmd
		}
		if m.filtering {
			switch key {
			case "esc":
				m.search.SetValue("")
				m.filtering = false
				m.search.Blur()
			case "enter":
				m.filtering = false
				m.search.Blur()
			default:
				var cmd tea.Cmd
				m.search, cmd = m.search.Update(msg)
				m.clamp()
				return m, cmd
			}
			m.clamp()
			return m, nil
		}
		if m.detail {
			switch key {
			case "esc", "enter", "q":
				m.detail = false
			case "o":
				return m, m.open()
			case "a":
				return m, m.compose()
			case "r":
				return m, m.refresh()
			default:
				var cmd tea.Cmd
				m.viewport, cmd = m.viewport.Update(msg)
				return m, cmd
			}
			return m, nil
		}
		switch key {
		case "q":
			m.shutdown()
			return m, tea.Quit
		case "h", "left", "shift+tab":
			m.column = max(0, m.column-1)
		case "l", "right", "tab":
			m.column = min(len(board.Columns)-1, m.column+1)
		case "1", "2", "3", "4", "5", "6", "7":
			m.column = int(key[0] - '1')
		case "j", "down":
			m.selected[m.column]++
		case "k", "up":
			m.selected[m.column]--
		case "g", "home":
			m.selected[m.column] = 0
		case "G", "end":
			m.selected[m.column] = len(m.cards(m.column)) - 1
		case "pgdown", "ctrl+d":
			m.selected[m.column] += m.slots()
		case "pgup", "ctrl+u":
			m.selected[m.column] -= m.slots()
		case "/":
			m.filtering = true
			return m, m.search.Focus()
		case "esc":
			m.search.SetValue("")
		case "?":
			m.help = true
			m.updateHelp()
			m.viewport.GotoTop()
		case "O":
			m.pickingOrg = true
			m.orgIndex = 0
			m.orgListSelected = false
			m.orgInput.SetValue("")
			if m.orgLoading {
				return m, m.orgInput.Focus()
			}
			m.orgLoading = true
			return m, tea.Batch(m.orgInput.Focus(), m.loadOrganizations())
		case "r":
			return m, m.refresh()
		case "o":
			return m, m.open()
		case "a":
			return m, m.compose()
		case "enter":
			if p := m.current(); p != nil {
				m.detail, m.detailID = true, p.ID()
				m.updateDetail()
				m.viewport.GotoTop()
			}
		}
		m.clamp()
	}
	if m.filtering {
		var cmd tea.Cmd
		m.search, cmd = m.search.Update(msg)
		return m, cmd
	}
	if m.pickingOrg {
		var cmd tea.Cmd
		m.orgInput, cmd = m.orgInput.Update(msg)
		return m, cmd
	}
	if m.composing && !m.sending {
		var cmd tea.Cmd
		m.editor, cmd = m.editor.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) compose() tea.Cmd {
	if m.sending {
		m.notice = "An agent handoff is still running."
		return nil
	}
	pr := m.current()
	if m.detail {
		pr = m.find(m.detailID)
	}
	if pr == nil {
		return nil
	}
	if m.promptPR.ID() != pr.ID() {
		m.sendError = ""
	}
	m.promptPR, m.composing = *pr, true
	m.editor.SetValue(m.prompts[pr.ID()])
	return m.editor.Focus()
}

func (m *Model) beginRefresh() {
	if m.cancel != nil {
		m.cancel()
	}
	m.runCtx, m.cancel = context.WithTimeout(m.ctx, 90*time.Second)
	m.loading = true
	m.generation++
	m.lastError = ""
	m.cached = m.snapshot.Org != ""
	m.snapshot.PRs = append([]board.PR{}, m.snapshot.PRs...)
	for i := range m.snapshot.PRs {
		m.snapshot.PRs[i].Refreshing = true
	}
	m.started, m.stage = time.Now(), "Starting refresh"
	m.completed, m.total = 0, 0
}

func (m *Model) refresh() tea.Cmd {
	if m.loading || m.config.Org == "" {
		return nil
	}
	m.beginRefresh()
	return tea.Batch(m.load(), m.clock())
}

func (m *Model) applyProgress(p github.Progress) {
	old := m.current()
	if p.Stage != "" {
		m.stage = p.Stage
	}
	if p.Warning != "" {
		m.notice = clean(p.Warning)
	}
	if p.Snapshot != nil || p.PR != nil || p.Stage != "" {
		m.completed, m.total = p.Completed, p.Total
	}
	m.snapshot = github.ApplyProgress(m.snapshot, p)
	if old != nil {
		m.selectID(old.ID())
	}
	m.clamp()
	if m.detail {
		m.updateDetail()
	}
}

func (m Model) loadOrganizations() tea.Cmd {
	return func() tea.Msg {
		if m.options.Organizations == nil {
			return organizationsLoaded{}
		}
		ctx, cancel := context.WithTimeout(m.ctx, 20*time.Second)
		defer cancel()
		names, err := m.options.Organizations(ctx)
		return organizationsLoaded{names: names, err: err}
	}
}

func (m Model) matchingOrganizations() []string {
	var matches []string
	term := strings.ToLower(strings.TrimSpace(m.orgInput.Value()))
	for _, org := range m.orgs {
		if config.ValidName(org) && strings.Contains(strings.ToLower(org), term) {
			matches = append(matches, org)
		}
	}
	return matches
}

func (m Model) updateOrganizationPicker(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.selecting {
		return m, nil
	}
	switch msg.String() {
	case "esc":
		if m.config.Org != "" {
			m.pickingOrg = false
			m.orgInput.Blur()
		}
		return m, nil
	case "up", "shift+tab", "ctrl+p":
		m.orgIndex = max(0, m.orgIndex-1)
		m.orgListSelected = true
	case "down", "tab", "ctrl+n":
		m.orgIndex = min(max(0, len(m.matchingOrganizations())-1), m.orgIndex+1)
		m.orgListSelected = true
	case "enter":
		org := strings.TrimSpace(m.orgInput.Value())
		matches := m.matchingOrganizations()
		if len(matches) > 0 && (org == "" || m.orgListSelected) {
			org = matches[min(m.orgIndex, len(matches)-1)]
		}
		if !config.ValidName(org) {
			m.orgError = "Choose or enter a valid organization name."
			return m, nil
		}
		if m.cancel != nil {
			m.cancel()
		}
		m.generation++ // Ignore every late result from the previous org.
		m.loading, m.selecting = false, true
		m.config.Org = org
		m.snapshot = github.Snapshot{}
		m.cached, m.stale, m.lastError = false, false, ""
		m.column, m.selected, m.offset = 0, [7]int{}, [7]int{}
		m.detail, m.help = false, false
		m.search.SetValue("")
		generation := m.generation
		return m, func() tea.Msg {
			var snapshot github.Snapshot
			var err error
			if m.options.Select != nil {
				ctx, cancel := context.WithTimeout(m.ctx, 10*time.Second)
				defer cancel()
				snapshot, err = m.options.Select(ctx, org)
			}
			return organizationSelected{generation: generation, snapshot: snapshot, err: err}
		}
	default:
		var cmd tea.Cmd
		m.orgInput, cmd = m.orgInput.Update(msg)
		m.orgIndex = 0
		m.orgListSelected = false
		return m, cmd
	}
	return m, nil
}

func (m Model) open() tea.Cmd {
	p := m.current()
	if m.detail {
		p = m.find(m.detailID)
	}
	if p == nil || m.config.Demo {
		return nil
	}
	repo, number := p.Repo, fmt.Sprint(p.Number)
	return func() tea.Msg {
		// Argument array, never a shell. gh constructs the GitHub URL.
		ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
		defer cancel()
		err := exec.CommandContext(ctx, "gh", "pr", "view", number, "--repo", "github.com/"+repo, "--web").Run()
		return browserResult{err}
	}
}

func (m Model) cards(column int) []board.PR {
	var cards []board.PR
	term := strings.ToLower(m.search.Value())
	for _, p := range m.snapshot.PRs {
		if p.Column == board.Columns[column] &&
			strings.Contains(strings.ToLower(p.ID()+" "+p.Title), term) {
			cards = append(cards, p)
		}
	}
	return cards
}

func (m Model) current() *board.PR {
	cards := m.cards(m.column)
	if len(cards) == 0 {
		return nil
	}
	p := cards[max(0, min(m.selected[m.column], len(cards)-1))]
	return &p
}

func (m Model) find(id string) *board.PR {
	for _, p := range m.snapshot.PRs {
		if p.ID() == id {
			return &p
		}
	}
	return nil
}

func (m *Model) selectID(id string) {
	for col := range board.Columns {
		for i, p := range m.cards(col) {
			if p.ID() == id {
				m.column, m.selected[col] = col, i
				return
			}
		}
	}
}

func (m Model) slots() int { return max(1, (m.height-9)/9) }

func (m *Model) clamp() {
	for col := range board.Columns {
		count := len(m.cards(col))
		m.selected[col] = max(0, min(m.selected[col], count-1))
		m.offset[col] = min(m.offset[col], m.selected[col])
		if m.selected[col] >= m.offset[col]+m.slots() {
			m.offset[col] = m.selected[col] - m.slots() + 1
		}
	}
}

func (m *Model) resizeDetail() {
	m.viewport.SetWidth(max(1, m.width-6))
	m.viewport.SetHeight(max(1, m.height-8))
	if m.detail {
		m.updateDetail()
	} else if m.help {
		m.updateHelp()
	}
}

func (m *Model) updateHelp() {
	m.viewport.SetContent(ansi.Wrap(helpText, max(1, m.width-6), ""))
}

const helpText = `KEYBOARD

  h/l · ←/→ · tab/shift-tab   Move between columns
  1–7                        Jump to a column
  j/k · ↑/↓                  Select a PR
  g/G · home/end             First/last card
  ctrl+d/u · page down/up    Move one page
  enter                      PR details and required checks
  o                          Open PR in browser
  O                          Choose organization (remembered)
  a                          Write an instruction for OpenCode
  /                          Filter title, repository, number
  esc                        Clear filter / close details
  r                          Refresh now
  q · ctrl+c                 Quit (q closes details first)

CLASSIFICATION

  CR-approved, conflict-free PRs needing a human review appear
  in Human review, including drafts and PRs with failing CI.
  Ready needs 2 approvals, including a human, no conflicts,
  required CI passing (or not required), and a CLEAN merge state.
  Blocked includes CI failures, conflicts, and merge-rule blockers.
  Draft age uses all GitHub updates, including bot activity.
  Archived repositories are excluded.

  Monitoring is read-only. Agent handoff requires Ctrl-S.`

func (m *Model) updateDetail() {
	p := m.find(m.detailID)
	if p == nil {
		m.viewport.SetContent("This PR is no longer in the open-PR results.")
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n%s\n\n%s\nUpdated %s\nMerge: %s / %s\nReview decision: %s\n",
		clean(p.ID()), clean(p.Title), clean(p.URL), p.UpdatedAt.Local().Format(time.RFC1123),
		p.Mergeable, p.MergeState, p.ReviewDecision)
	b.WriteString("\nREVIEWS\n")
	if len(p.Reviews) == 0 {
		b.WriteString("  No active opinionated reviews\n")
	}
	for _, r := range p.Reviews {
		kind := "human"
		if r.Bot {
			kind = "bot"
		}
		fmt.Fprintf(&b, "  %s (%s): %s\n", clean(r.Login), kind, clean(r.State))
	}
	b.WriteString("\nREQUIRED CHECKS ONLY\n  " + p.CI.Label() + "\n")
	if p.CI.Source != "" {
		fmt.Fprintf(&b, "  Source: %s commit %s\n", clean(p.CI.Source), clean(p.CI.Commit))
	}
	if p.CI.Error != "" {
		b.WriteString("  " + clean(p.CI.Error) + "\n")
	}
	for _, c := range p.CI.Checks {
		fmt.Fprintf(&b, "  %-8s %s\n", c.State, clean(c.Name))
	}
	b.WriteString("\nBLOCKERS\n")
	if len(p.Blockers) == 0 {
		b.WriteString("  None detected\n")
	}
	for _, blocker := range p.Blockers {
		b.WriteString("  • " + clean(blocker) + "\n")
	}
	m.viewport.SetContent(ansi.Wrap(b.String(), max(1, m.width-6), ""))
}

// Remove all terminal escape/control characters from remote content. Metadata
// may contain ANSI/OSC sequences; it is text, not terminal instructions.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, ansi.Strip(s))
}

var (
	muted  = lipgloss.NewStyle().Foreground(lipgloss.Color("#8B93A7"))
	bright = lipgloss.NewStyle().Foreground(lipgloss.Color("#E4E8F1"))
	accent = lipgloss.NewStyle().Foreground(lipgloss.Color("#B5A0FF")).Bold(true)
	good   = lipgloss.NewStyle().Foreground(lipgloss.Color("#83D6A5"))
	bad    = lipgloss.NewStyle().Foreground(lipgloss.Color("#F38BA8"))
	warn   = lipgloss.NewStyle().Foreground(lipgloss.Color("#F2CA81"))
)

func ciStyle(state string) lipgloss.Style {
	switch state {
	case "pass":
		return good
	case "fail", "missing":
		return bad
	case "none":
		return muted
	default:
		return warn
	}
}

func age(t time.Time) string {
	d := time.Since(t)
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", max(0, int(d.Minutes())))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func fit(s string, width int) string { return ansi.Truncate(s, max(1, width), "…") }

func (m Model) card(p board.PR, width int, selected bool) string {
	inner := max(1, width-4)
	titleLines := strings.Split(ansi.Wrap(clean(p.Title), inner, ""), "\n")
	title := fit(titleLines[0], inner) + "\n "
	if len(titleLines) > 1 {
		line := titleLines[1]
		if len(titleLines) > 2 {
			line += "…"
		}
		title = fit(titleLines[0], inner) + "\n" + fit(line, inner)
	}
	humans, _ := p.Approvals()
	rabbit := "CR —"
	switch p.Rabbit() {
	case "APPROVED":
		rabbit = "CR ✓"
	case "CHANGES_REQUESTED":
		rabbit = "CR ✗ changes"
	}
	reviews := fmt.Sprintf("Human %d  ·  %s", humans, rabbit)
	footer := "Updated " + age(p.UpdatedAt)
	if p.Draft {
		footer = "Draft · " + age(p.UpdatedAt)
	}
	if p.Mergeable == "CONFLICTING" {
		footer = "⚠ Conflicts · " + age(p.UpdatedAt)
	}
	ciLabel := p.CI.Label()
	if p.Refreshing {
		ciLabel += " ↻"
	}
	color := lipgloss.Color("#3B4357")
	if selected {
		color = lipgloss.Color("#B5A0FF")
	}
	content := strings.Join([]string{
		accent.Render(fit(clean(p.ID()), inner)),
		bright.Render(title),
		muted.Render(fit(reviews, inner)),
		ciStyle(p.CI.State).Render(fit(ciLabel, inner)),
		muted.Render(fit(footer, inner)),
	}, "\n")
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).
		BorderForeground(color).Padding(0, 1).Width(width).Render(content)
}

func (m Model) boardView() string {
	visible := max(1, min(7, (m.width+1)/34))
	first := min(max(0, m.column-visible+1), 7-visible)
	width := max(5, (m.width-(visible-1))/visible)
	columns := make([]string, 0, visible)
	for col := first; col < first+visible; col++ {
		cards := m.cards(col)
		style := muted
		if col == m.column {
			style = accent
		}
		title := style.Render(fit(fmt.Sprintf("%d %s · %d", col+1, board.Columns[col], len(cards)), width))
		lines := []string{title, ""}
		if len(cards) == 0 {
			lines = append(lines, muted.Render("  No PRs"))
		} else {
			start := min(m.offset[col], len(cards)-1)
			end := min(len(cards), start+m.slots())
			for i := start; i < end; i++ {
				lines = append(lines, m.card(cards[i], width, col == m.column && i == m.selected[col]), "")
			}
			lines = append(lines, muted.Render(fmt.Sprintf("  %d–%d of %d", start+1, end, len(cards))))
		}
		columns = append(columns, lipgloss.NewStyle().Width(width).Render(strings.Join(lines, "\n")))
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, intersperse(columns, " ")...)
}

func intersperse(items []string, sep string) []string {
	var result []string
	for i, s := range items {
		if i > 0 {
			result = append(result, sep)
		}
		result = append(result, s)
	}
	return result
}

func (m Model) View() tea.View {
	org := m.config.Org
	if org == "" {
		org = "choose organization"
	}
	header := accent.Render(" PRBOARD ") + muted.Render(" / "+clean(org))
	if m.config.Demo {
		header += warn.Render("  DEMO")
	}
	if m.cached {
		header += warn.Render("  CACHED")
	}
	header += muted.Render(fmt.Sprintf("  %d open · read-only", len(m.snapshot.PRs)))
	status := "Connecting to GitHub…"
	if !m.snapshot.FetchedAt.IsZero() {
		status = "Updated " + m.snapshot.FetchedAt.Local().Format("15:04:05") +
			" · @" + clean(m.snapshot.Author) + " · every " + m.config.Interval
	}
	if m.loading {
		status = fmt.Sprintf("%s · %ds elapsed", clean(m.stage), int(time.Since(m.started).Seconds()))
		if m.total > 0 {
			status += fmt.Sprintf(" · %d/%d PRs", m.completed, m.total)
		}
	}
	if m.lastError != "" {
		prefix := "PARTIAL"
		if m.stale {
			prefix = "STALE"
		}
		status = prefix + " · " + m.lastError + " · retry " + m.retryDelay().String()
	}
	var body string
	footer := " h/l columns  j/k cards  enter details  a agent  o browser  O org  / filter  r refresh  ? help  q quit"
	if m.composing {
		body = accent.Render("SEND TO OPENCODE") + "\n\n" +
			clean(m.promptPR.ID()) + "\n" + clean(m.promptPR.Title) + "\n\n" +
			m.editor.View() + "\n\n" +
			muted.Render("Uses the PR's existing Herdr worktree, or hwt checkout --reuse.") + "\n" +
			muted.Render("Starts a dedicated OpenCode tab. Does not interrupt unrelated agents.")
		if m.sending {
			status = "Preparing worktree and sending instruction…"
		}
		if m.sendError != "" {
			status = m.sendError
		}
		footer = " enter newline  ctrl+s send instruction  esc keep draft and return"
	} else if m.pickingOrg {
		body = "CHOOSE ORGANIZATION\n\n" + m.orgInput.View() + "\n\n"
		if m.selecting {
			body += "Restoring saved cards…\n"
		} else if m.orgLoading {
			body += "Loading your organizations…\n"
		}
		matches := m.matchingOrganizations()
		start := max(0, m.orgIndex-max(1, m.height-17)+1)
		end := min(len(matches), start+max(1, m.height-17))
		for i := start; i < end; i++ {
			line := "  " + matches[i]
			if i == m.orgIndex {
				line = accent.Render("› " + matches[i])
			}
			body += line + "\n"
		}
		if len(matches) == 0 && !m.orgLoading {
			body += "Enter an organization name directly.\n"
		}
		if m.orgError != "" {
			body += "\n" + warn.Render(fit(m.orgError, m.width-2))
		}
		footer = " type org name  ↑/↓ choose suggestion  enter confirm  esc cancel  ctrl+c quit"
		status = "Your selection is remembered. Personal repositories are excluded."
	} else if m.help {
		body = m.viewport.View()
		footer = " j/k scroll  ? / esc close help"
	} else if m.detail {
		body = m.viewport.View()
		footer = " j/k scroll  a agent  o browser  r refresh  enter/esc back"
	} else {
		body = m.boardView()
	}
	filter := muted.Render(" Required checks only · ")
	for col := range board.Columns {
		style := muted
		if col == m.column {
			style = accent
		}
		filter += style.Render(fmt.Sprintf("%d:%d ", col+1, len(m.cards(col))))
	}
	if m.filtering || m.search.Value() != "" {
		filter = m.search.View()
	}
	if m.notice != "" {
		status += " · " + m.notice
	}
	statusStyle := muted
	if m.lastError != "" || m.sendError != "" && m.composing {
		statusStyle = warn
	}
	lines := []string{
		fit(header, m.width), statusStyle.Render(fit(status, m.width)), "",
		fit(filter, m.width), "", body,
	}
	// Bound the frame to the terminal; even very small panes must not cause
	// scrollback churn. Leave the footer on the final row.
	content := strings.Split(strings.Join(lines, "\n"), "\n")
	if len(content) > m.height-1 {
		content = content[:max(0, m.height-1)]
	}
	for len(content) < m.height-1 {
		content = append(content, "")
	}
	content = append(content, muted.Render(fit(footer, m.width)))
	for i := range content {
		content[i] = fit(content[i], m.width)
	}
	view := tea.NewView(strings.Join(content, "\n"))
	view.AltScreen = true
	return view
}
