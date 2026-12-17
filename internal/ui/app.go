// Package ui is the Bubble Tea front end of bt.
package ui

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/dispatch"
	"github.com/FoamScience/beads-tui/internal/goals"
	"github.com/FoamScience/beads-tui/internal/slurm"
	"github.com/charmbracelet/x/ansi"
)

// View is one tab of the app; list-shaped views embed issueList.
type View interface {
	Name() string
	Rebuild(a *App)
	Update(a *App, k tea.KeyPressMsg) (bool, tea.Cmd)
	Render(a *App, w, h int) string
	Selected() *bd.Issue
	Hints() []string
}

type (
	snapshotMsg struct {
		bd.Load
		err error
		gen int
	}
	tickMsg  time.Time
	stampMsg struct {
		stamp string
		err   error
		gen   int // the load generation the poll started at; a later load makes it stale
	}
	writeDoneMsg struct {
		desc string
		err  error
	}
	flashMsg struct {
		text string
		err  bool
	}
)

const (
	splitMinWidth = 140
	minW, minH    = 60, 15
	changedFor    = 90 * time.Second
	loadGap       = 10 * time.Second // between a load's end and the next one a DB change starts
)

type App struct {
	client  bd.Client
	snap    *bd.Snapshot
	prefix  string
	host    string
	user    string
	idWidth int

	views  []View
	active int
	w, h   int

	detail      *detail
	detailOpen  bool                // full-screen detail in narrow terminals
	focusDetail bool                // keys go to the detail pane
	override    *bd.Issue           // detail target picked from search or a link, outside the current view
	search      *searchIndex        // built on the first / after each snapshot
	relatedOf   map[string][]string // related bead ids per bead, for the detail pane; cleared with search
	relatedBusy bool
	relatedVer  int // bumped when a lookup lands, so the detail pane redraws
	indexBusy   bool
	snapGen     int      // bumped when the snapshot loads or a local edit changes indexed text; drops the index
	editVer     int      // bumped on every rebuild, so the detail pane redraws linked marks and filters
	history     []string // issues opened through detail links; "" stands for the view's selection

	modal        *modal
	help         bool
	marks        map[string]bool        // issues picked with space; actions apply to all of them
	herdr        map[string]agentPane   // live agent panes by Claude session id; nil when herdr is unavailable
	detailX      int                    // first column of the split detail pane at the last render, -1 when not split
	tabEnds      []int                  // column after each tab label in the header at the last render
	sessionNames map[string]sessionInfo // titles of ended sessions, read from their transcripts
	pulses       map[string]pulse       // what live sessions' transcripts say they are doing
	scanning     bool                   // a pulse scan is running
	jobs         *jobStore              // Slurm jobs; nil on machines without a queue
	lanes        *dispatch.Config       // lanes.toml, for lane gaps; nil without one
	allow        dispatch.Allow
	orch         map[string]orchLane // orchestrate lanes by name, for the beads their watchers would miss; nil without any
	state        *state
	goals        *goals.Set
	goalsErr     error
	goalTags     map[string][]string // item bead id -> goal ids of the current cycle
	changed      map[string]time.Time

	issues   []bd.Issue // the rows behind snap; deltas merge into them
	stamp    string     // working set hash at the last applied load
	head     string     // HEAD commit at the last applied load; the next delta diffs from it
	gen      int        // id of the newest load; older results are dropped
	retryAt  time.Time
	loading  bool
	polling  bool // a change-stamp poll is in flight
	failed   bool // a write since pending was last 0 failed; its optimistic change needs a full read to revert
	pending  int
	lastLoad time.Time
	loadErr  error
	flash    string
	flashErr bool
	flashAt  time.Time
	notice   string // stays in the footer until a key is pressed
	lastSync time.Time
	cached   bool // showing the on-disk snapshot until the first bd load lands
	merge    mergeState
}

func New(client bd.Client) *App {
	host, _ := os.Hostname()
	a := &App{
		client:       client,
		snap:         bd.NewSnapshot(nil),
		host:         host,
		user:         os.Getenv("USER"),
		detail:       newDetail(),
		relatedOf:    map[string][]string{},
		changed:      map[string]time.Time{},
		marks:        map[string]bool{},
		sessionNames: map[string]sessionInfo{},
		pulses:       map[string]pulse{},
		state:        loadState(),
		idWidth:      8,
		loading:      true,
	}
	a.views = []View{newNow(), newActivity(), newInbox(), newReady(), newMemories(), newMilestones(), newWorkflows(), newGraph(), newTriage(), newLive(), newGoals()}
	if slurm.Available() {
		a.jobs = &jobStore{}
		a.views = append(a.views, newJobs())
	}
	a.views = append(a.views, newTopics())
	a.loadGoals()
	if cached := loadCache(client.Dir); len(cached) > 0 {
		a.issues = cached
		a.setSnapshot(bd.NewSnapshot(cached))
		a.cached = true
	}
	return a
}

func (a *App) Init() tea.Cmd {
	cmds := []tea.Cmd{a.load(), tick(), tea.RequestBackgroundColor, a.herdrPoll()}
	if err := a.topics().loadErr; err != nil {
		cmds = append(cmds, flashErr(fmt.Errorf("topics: %w", err)))
	}
	if a.goalsErr != nil {
		cmds = append(cmds, flashErr(fmt.Errorf("goals: %w", a.goalsErr)))
	}
	return tea.Batch(cmds...)
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// load reads the whole DB; the cache is refreshed only from full reads, plus on quit.
func (a *App) load() tea.Cmd {
	return a.read("", "")
}

// refresh reads the issues whose rows changed since the last load, deletions included.
func (a *App) refresh() tea.Cmd {
	return a.read(a.head, a.stamp)
}

func (a *App) read(since, stamp string) tea.Cmd {
	a.loading = true
	a.gen++
	gen, c := a.gen, a.client
	return func() tea.Msg {
		l, err := c.Load(since, stamp)
		if err == nil && l.Full {
			saveCache(c.Dir, l.Issues)
		}
		return snapshotMsg{l, err, gen}
	}
}

func (a *App) quit() tea.Cmd {
	if !a.cached && len(a.issues) > 0 {
		saveCache(a.client.Dir, a.issues)
	}
	return tea.Quit
}

func flash(s string) tea.Cmd { return func() tea.Msg { return flashMsg{text: s} } }

func flashErr(err error) tea.Cmd {
	return func() tea.Msg { return flashMsg{text: err.Error(), err: true} }
}

// write runs a bd mutation; mutate applies the expected change locally so the UI does not wait for the reload.
func (a *App) write(desc string, mutate func(), args ...string) tea.Cmd {
	if mutate != nil {
		mutate()
		a.rebuild()
	}
	a.pending++
	a.flash, a.flashErr, a.flashAt = "⟳ "+desc, false, time.Now()
	c := a.client
	return func() tea.Msg { return writeDoneMsg{desc, c.Exec(args...)} }
}

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m, cmd := a.handle(msg)
	return m, tea.Batch(cmd, a.backgroundCmd(), a.beadJobsCmd())
}

func (a *App) handle(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case relatedMsg:
		a.relatedBusy = false
		if msg.gen == a.snapGen {
			a.relatedOf[msg.id] = msg.ids
			a.relatedVer++
		}
		return a, nil
	case indexMsg:
		a.indexBusy = false
		if msg.gen == a.snapGen && a.search == nil {
			a.search = msg.x
			if a.modal != nil && a.modal.rank != nil {
				a.modal.filter()
			}
			return a, a.topics().match(a)
		}
		return a, nil
	case tea.WindowSizeMsg:
		a.w, a.h = msg.Width, msg.Height
		return a, nil
	case tea.BackgroundColorMsg:
		a.detail.dark = msg.IsDark()
		a.detail.md, a.detail.inl = nil, nil
		return a, nil
	case snapshotMsg:
		if msg.gen != a.gen {
			return a, nil
		}
		a.loading = false
		a.loadErr = msg.err
		if msg.err != nil {
			a.retryAt = time.Now().Add(5 * time.Second)
			return a, nil
		}
		// a snapshot read before an in-flight write would undo its optimistic change; the post-write load follows
		if a.pending == 0 {
			fresh := !a.cached && len(a.snap.Issues) > 0
			old := a.snap
			a.stamp, a.head, a.lastLoad, a.cached = msg.Stamp, msg.Head, time.Now(), false
			switch {
			case msg.Full:
				a.issues = msg.Issues
			case len(msg.Issues) > 0 || len(msg.Gone) > 0:
				a.issues = bd.Merge(a.issues, msg.Issues, msg.Gone)
			default:
				return a, nil
			}
			a.setSnapshot(bd.NewSnapshot(a.issues))
			if fresh {
				return a, a.alert(old)
			}
		}
		return a, nil
	case tickMsg:
		cmds := []tea.Cmd{tick()}
		if time.Time(msg).Second()%herdrEvery == 0 {
			cmds = append(cmds, a.herdrPoll())
		}
		cmds = append(cmds, a.mergeScan(), a.jobsPoll())
		if !a.loading && a.pending == 0 {
			switch {
			case a.loadErr != nil && time.Now().After(a.retryAt):
				cmds = append(cmds, a.refresh())
			case a.loadErr == nil && !a.polling && time.Since(a.lastLoad) > loadGap:
				a.polling = true
				c, gen := a.client, a.gen
				cmds = append(cmds, func() tea.Msg {
					s, err := c.ChangeStamp()
					return stampMsg{s, err, gen}
				})
			}
		}
		return a, tea.Batch(cmds...)
	case stampMsg:
		a.polling = false
		if msg.gen != a.gen {
			return a, nil
		}
		if msg.err != nil {
			a.loadErr, a.retryAt = msg.err, time.Now().Add(5*time.Second)
			return a, nil
		}
		if msg.stamp != a.stamp && !a.loading && a.pending == 0 {
			return a, a.refresh()
		}
		return a, nil
	case writeDoneMsg:
		a.pending--
		a.failed = a.failed || msg.err != nil
		if msg.err != nil {
			a.flash, a.flashErr = msg.err.Error(), true
		} else {
			a.flash, a.flashErr = "✓ "+msg.desc, false
			if msg.desc == "sync" {
				a.lastSync = time.Now()
			}
		}
		a.flashAt = time.Now()
		if a.pending == 0 {
			// a failed write leaves its optimistic change in place, and only a full read reverts it
			if a.failed {
				a.failed = false
				return a, a.load()
			}
			return a, a.refresh()
		}
		return a, nil
	case herdrMsg:
		if msg.err == nil {
			a.herdr = msg.panes
		}
		a.topics().Rebuild(a)
		a.views[a.viewIndex("Activity")].Rebuild(a)
		return a, tea.Batch(a.nameEndedSessions(), a.pulseScan(), loadLanes)
	case pulseMsg:
		a.pulses, a.scanning = msg, false
		a.views[a.viewIndex("Activity")].Rebuild(a)
		return a, nil
	case jobsMsg:
		return a, a.jobsRead(msg)
	case jobCancelMsg:
		return a, a.jobCancelled(msg)
	case jobAgentMsg:
		return a, a.jobAgent(msg)
	case lanesMsg:
		a.lanes, a.allow, a.orch = msg.cfg, msg.allow, msg.orch
		a.views[a.viewIndex("Activity")].Rebuild(a)
		return a, nil
	case sessionNamesMsg:
		for id, info := range msg {
			a.sessionNames[id] = info
		}
		return a, nil
	case wlKeysMsg:
		// the picker may have been closed or replaced while wl ran
		if a.modal == msg.m {
			msg.m.options = append(msg.m.options, msg.opts...)
			msg.m.filter()
		}
		return a, nil
	case mergesMsg:
		return a, a.mergesDone(msg)
	case flashMsg:
		a.flash, a.flashErr, a.flashAt = msg.text, msg.err, time.Now()
		return a, nil
	case beadJobsMsg:
		a.beadJobsRead(msg)
		return a, nil
	case commentsMsg:
		if msg.err != nil {
			delete(a.detail.comments, msg.id)
			return a, flashErr(msg.err)
		}
		if msg.comments == nil {
			msg.comments = []bd.Comment{}
		}
		a.detail.comments[msg.id] = msg.comments
		return a, nil
	case tea.KeyPressMsg:
		return a, a.key(msg)
	case tea.MouseWheelMsg:
		return a, a.wheel(msg.Mouse())
	case tea.MouseClickMsg:
		return a, a.click(msg.Mouse())
	case tea.PasteMsg:
		if a.modal != nil {
			return a, a.modal.forward(msg)
		}
		return a, nil
	}
	if a.modal != nil {
		if cmd := a.modal.forward(msg); cmd != nil {
			return a, cmd
		}
	}
	for _, v := range a.views {
		if h, ok := v.(interface {
			Msg(*App, tea.Msg) tea.Cmd
		}); ok {
			if cmd := h.Msg(a, msg); cmd != nil {
				return a, cmd
			}
		}
	}
	return a, nil
}

func (a *App) setSnapshot(s *bd.Snapshot) {
	now := time.Now()
	if len(a.snap.Issues) > 0 {
		for _, is := range s.Issues {
			if old := a.snap.ByID[is.ID]; old == nil || !old.UpdatedAt.Equal(is.UpdatedAt) {
				a.changed[is.ID] = now
			}
		}
	}
	for id, t := range a.changed {
		if now.Sub(t) > changedFor {
			delete(a.changed, id)
		}
	}
	a.snap = s
	a.dropIndex()
	if len(s.Issues) > 0 {
		a.prefix = strings.SplitN(s.Issues[0].ID, "-", 2)[0] + "-"
	}
	a.idWidth = 6
	for _, is := range s.Issues {
		if !is.Closed() {
			a.idWidth = max(a.idWidth, min(len(a.shortID(is.ID)), 14))
		}
	}
	if a.override != nil {
		a.override = s.Find(a.override.ID)
	}
	a.rebuild()
}

func (a *App) rebuild() {
	a.editVer++
	for _, v := range a.views {
		v.Rebuild(a)
	}
}

func (a *App) recentlyChanged(id string) bool {
	t, ok := a.changed[id]
	return ok && time.Since(t) < changedFor
}

func (a *App) shortID(id string) string { return strings.TrimPrefix(id, a.prefix) }

func (a *App) machine(is *bd.Issue) string {
	m := is.LabelWithPrefix("machine:")
	if a.user != "" {
		m = strings.TrimPrefix(m, a.user+"-")
	}
	return m
}

func (a *App) selected() *bd.Issue {
	if a.override != nil {
		return a.override
	}
	return a.views[a.active].Selected()
}

// split shows the detail pane beside list views; Graph and Workflows use the full width themselves.
func (a *App) split() bool {
	switch a.views[a.active].(type) {
	case *graphView, *workflowsView, *liveView, *memoriesView, *goalsView, *jobsView:
		return false
	}
	return a.w >= splitMinWidth
}

func (a *App) key(msg tea.KeyPressMsg) tea.Cmd {
	a.notice = ""
	k := msg.String()
	if k == "ctrl+c" {
		return a.quit()
	}
	if a.modal != nil {
		m := a.modal
		done, cmd := m.update(msg)
		if done && a.modal == m {
			a.modal = nil
		}
		return cmd
	}
	if a.help {
		a.help = false
		return nil
	}
	if k == "ctrl+o" {
		a.state.MouseOff = !a.state.MouseOff
		msg := "mouse on: wheel scrolls, shift+drag selects text"
		if a.state.MouseOff {
			msg = "mouse off: drag selects text, wheel inactive"
		}
		return tea.Batch(flash(msg), saveState(a))
	}
	if a.focusDetail || a.detailOpen || a.override != nil {
		if pg := &a.detail.pg; pg.count != "" && pg.pending == "" && k != "g" && k != "z" && !(len(k) == 1 && k[0] >= '0' && k[0] <= '9') {
			defer func() { pg.count = "" }() // a count only applies to the motion right after it
		}
		switch k {
		case "esc", "q":
			if n := len(a.history); n > 0 {
				prev := a.history[n-1]
				a.history = a.history[:n-1]
				a.override = a.snap.Find(prev)
				return nil
			}
			a.focusDetail, a.detailOpen, a.override = false, false, nil
			return nil
		case "tab":
			a.detail.moveLink(1)
			return nil
		case "shift+tab":
			a.detail.moveLink(-1)
			return nil
		case "enter":
			if id, ok := strings.CutPrefix(a.detail.selectedLink(), jobLink); ok {
				return a.openJob(id)
			}
			if t := a.snap.Find(a.detail.selectedLink()); t != nil {
				cur := ""
				if a.override != nil {
					cur = a.override.ID
				}
				a.history = append(a.history, cur)
				a.override, a.focusDetail = t, true
				return a.detail.loadComments(a, t)
			}
			return nil
		case "Z":
			a.toggleCollapse()
			return nil
		case "&":
			return a.linkRelated()
		case "/":
			a.modal = newPrompt("Search in "+a.shortID(a.selected().ID), a.detail.pg.search, func(q string) tea.Cmd {
				if q != "" && !a.detail.pg.Search(q) {
					return flash("no match for " + q)
				}
				return nil
			})
			return nil
		}
		if a.detail.pg.Key(k) {
			a.detail.linkSel = -1
			return nil
		}
		// actions whose keys are vim motions here: i note, t label, = estimate
		if alt, ok := map[string]string{"i": "n", "t": "l", "=": "e"}[k]; ok {
			k = alt
		}
		if cmd, ok := a.action(k); ok {
			return cmd
		}
		return nil
	}
	v := a.views[a.active]
	if ok, cmd := v.Update(a, msg); ok {
		return tea.Batch(cmd, a.detail.loadComments(a, a.selected()))
	}
	switch k {
	case "q":
		return a.quit()
	case "?":
		a.help = true
		return nil
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		return a.switchTo(int(k[0] - '1'))
	case "i":
		return a.switchTo(a.viewIndex("Inbox"))
	case "b":
		return a.switchTo(a.viewIndex("Milestones"))
	case "0":
		return a.switchTo(a.viewIndex("Live"))
	case "@":
		return a.switchTo(a.viewIndex("Goals"))
	case "!":
		if a.jobs == nil {
			return flash("no Slurm queue on this machine")
		}
		return a.switchTo(a.viewIndex("Jobs"))
	case "#":
		return a.switchTo(a.viewIndex("Topics"))
	case "space":
		if is := a.selected(); is != nil {
			if a.marks[is.ID] {
				delete(a.marks, is.ID)
			} else {
				a.marks[is.ID] = true
			}
			a.views[a.active].Update(a, tea.KeyPressMsg{Code: 'j', Text: "j"})
		}
		return nil
	case "esc":
		a.marks = map[string]bool{}
		return nil
	case "M":
		switch a.views[a.active].(type) {
		case *graphView:
			return nil
		}
		a.modal = machinePicker(a)
		return nil
	case "tab":
		return a.switchTo(a.active + 1)
	case "shift+tab":
		return a.switchTo(a.active + len(a.views) - 1)
	case "enter", "l", "right":
		if a.selected() == nil {
			return nil
		}
		if a.split() {
			a.focusDetail = true
		} else {
			a.detailOpen = true
		}
		return a.detail.loadComments(a, a.selected())
	case "g":
		if is := a.selected(); is != nil {
			for i, v := range a.views {
				if g, ok := v.(*graphView); ok {
					g.setRoot(a, is)
					return a.switchTo(i)
				}
			}
		}
		return nil
	case "r":
		if a.jobs != nil {
			a.jobs.queueAsked, a.jobs.historyAsked, a.jobs.beadAsked = time.Time{}, time.Time{}, nil
		}
		return tea.Batch(a.load(), a.rescanMerges())
	case "/":
		a.modal = a.searchModal()
		return nil
	}
	if cmd, ok := a.action(k); ok {
		return cmd
	}
	return nil
}

func (a *App) switchTo(i int) tea.Cmd {
	a.active = i % len(a.views)
	cmd := a.detail.loadComments(a, a.selected())
	if v, ok := a.views[a.active].(interface{ Activate(*App) tea.Cmd }); ok {
		cmd = tea.Batch(cmd, v.Activate(a))
	}
	return cmd
}

func (a *App) toggleCollapse() {
	all := !a.detail.collapsed["description"]
	for _, s := range []string{"description", "design", "acceptance"} {
		a.detail.collapsed[s] = all
	}
}

func (a *App) searchModal() *modal {
	return a.issuePicker("Search issues", func(id string) tea.Cmd {
		a.override, a.history = a.snap.ByID[id], nil
		if a.override == nil {
			return nil
		}
		a.focusDetail = true
		return a.detail.loadComments(a, a.override)
	})
}

// issuePicker ranks every issue against what is typed and hands the picked id to onPick.
func (a *App) issuePicker(title string, onPick func(string) tea.Cmd) *modal {
	opts := make([]option, 0, len(a.snap.Issues))
	for _, is := range a.snap.Issues {
		opts = append(opts, option{value: is.ID, label: fmt.Sprintf("%s %s  %s  %s", statusGlyph[is.Status], a.shortID(is.ID), is.Title, strings.Join(is.Labels, " "))})
	}
	m := newPicker("", opts, onPick)
	m.input.Placeholder = "id, title, label or words from the body"
	m.wantsIndex = true
	// bound here: a reload while the modal is open swaps the snapshot and clears a.search;
	// until the background build for this snapshot lands, the plain substring filter stands in
	index, issues, gen := a.search, a.snap.Issues, a.snapGen
	// the M machine filter applies as on the list tabs; tab widens this search to every machine
	wide := a.machineFilter() == allMachines
	scope := func() {
		if wide {
			m.title, m.toggle = title+" on all machines", "this machine filter"
		} else {
			m.title, m.toggle = title+" on "+machineHint(a), "all machines"
		}
		if index == nil {
			m.title += sDim.Render("  indexing…")
		}
	}
	scope()
	m.onToggle = func() { wide = !wide; scope() }
	m.rank = func(q string) []int {
		if index == nil && a.search != nil && a.snapGen == gen {
			index = a.search
			scope()
		}
		var ranked []int
		if index == nil {
			ranked = m.substring() // options follow issues, so the indices line up
		} else {
			ranked = index.rank(q)
		}
		if wide {
			return ranked
		}
		kept := ranked[:0:0]
		for _, i := range ranked {
			if a.machineMatch(issues[i]) {
				kept = append(kept, i)
			}
		}
		return kept
	}
	m.filter()
	return m
}

func (a *App) View() tea.View {
	v := tea.NewView(a.render())
	v.AltScreen = true
	if !a.state.MouseOff {
		v.MouseMode = tea.MouseModeCellMotion // for the wheel; shift+drag still selects text in most terminals
	}
	v.WindowTitle = "bt"
	return v
}

func (a *App) render() string {
	if a.w == 0 {
		return ""
	}
	a.detailX, a.tabEnds = -1, nil
	if a.w < minW || a.h < minH {
		return lipgloss.Place(a.w, a.h, lipgloss.Center, lipgloss.Center,
			sWarn.Render(fmt.Sprintf("bt needs at least %dx%d (now %dx%d)", minW, minH, a.w, a.h)))
	}
	bodyH := a.h - 4
	a.detail.pg.focused = a.focusDetail || a.detailOpen || a.override != nil
	var body string
	v := a.views[a.active]
	switch {
	case a.help:
		body = a.helpView(bodyH)
	case (a.detailOpen || a.override != nil) && !a.split():
		body = a.detail.render(a, a.selected(), a.w, bodyH)
	case a.split():
		lw := a.w * 11 / 20
		a.detailX = lw + 2 // the detail pane starts after the separator column and its space
		left := v.Render(a, lw, bodyH)
		sep := strings.TrimRight(strings.Repeat(sRule.Render("│")+"\n", bodyH), "\n")
		right := a.detail.render(a, a.selected(), a.w-lw-2, bodyH)
		body = lipgloss.JoinHorizontal(lipgloss.Top,
			lipgloss.NewStyle().Width(lw).Height(bodyH).MaxHeight(bodyH).Render(left), sep, " ",
			lipgloss.NewStyle().Height(bodyH).MaxHeight(bodyH).Render(right))
	default:
		body = v.Render(a, a.w, bodyH)
	}
	body = lipgloss.NewStyle().Height(bodyH).MaxHeight(bodyH).MaxWidth(a.w).Render(body)
	if a.modal != nil {
		body = lipgloss.NewStyle().MaxHeight(bodyH).MaxWidth(a.w).Render(
			lipgloss.Place(a.w, bodyH, lipgloss.Center, lipgloss.Center, a.modal.view(a.w, bodyH)))
	}
	return a.header() + "\n" + rule(a.w) + "\n" + body + "\n" + rule(a.w) + "\n" + a.footer()
}

func (a *App) header() string {
	var st string
	switch {
	case a.loadErr != nil:
		st = sErr.Render("● load failed")
	case a.loading && a.cached:
		st = sWarn.Render("● cached, refreshing")
	case a.loading:
		st = sWarn.Render("● refreshing")
	default:
		st = sOK.Render("●") + sDim.Render(" "+age(a.lastLoad))
	}
	if n := a.pendingHuman(); n > 0 {
		st = sWarn.Render(fmt.Sprintf(icInbox+" %d", n)) + "  " + st
	}
	if !a.lastSync.IsZero() {
		st += sDim.Render("  ⇅ " + age(a.lastSync))
	}
	right := st + " "
	// the whole bar is for tabs: tighten spacing before anything is cut
	for _, sep := range []string{" ", ""} {
		tabs := " " + a.tabs(sep)
		if gap := a.w - lipgloss.Width(tabs) - lipgloss.Width(right); gap >= 1 {
			return tabs + strings.Repeat(" ", gap) + right
		}
	}
	return ansi.Truncate(" "+a.tabs("")+" "+right, a.w, "…")
}

// tabIcons are Nerd Font glyphs, one per view name.
var tabIcons = map[string]string{
	"Now": "\uf0e7", "Activity": "\uf1da", "Inbox": "\uf01c", "Backlog": "\uf0ae", "Memories": "\uf0eb",
	"Milestones": "\uf024", "Workflows": "\uf0c3", "Graph": "\uf126", "Triage": "\uf0b0", "Live": "\uf02d", "Goals": "\uf140",
	"Jobs": "\uf085", "Topics": "\uf0ca",
}

var superscript = strings.NewReplacer("0", "⁰", "1", "¹", "2", "²", "3", "³", "4", "⁴", "5", "⁵", "6", "⁶", "7", "⁷", "8", "⁸", "9", "⁹")

// tabLabel is the view's icon with its key as a superscript; the tenth tab answers to 0, Goals to @, Jobs to !, Topics to #.
func tabLabel(i int, v View) string {
	key := superscript.Replace(fmt.Sprint((i + 1) % 10))
	switch v.(type) {
	case *goalsView:
		key = "@"
	case *jobsView:
		key = "!"
	case *topicsView:
		key = "#"
	}
	return tabIcons[v.Name()] + key
}

// tabs renders the view switcher as icons.
func (a *App) tabs(sep string) string {
	out := make([]string, len(a.views))
	a.tabEnds = make([]int, len(a.views))
	x := 1 // the header's leading space
	for i, v := range a.views {
		label, st := tabLabel(i, v), sTabOff
		if i == a.active {
			st = sTabOn
		}
		out[i] = st.Render(label)
		x += lipgloss.Width(out[i])
		a.tabEnds[i] = x
		x += lipgloss.Width(sep)
	}
	return strings.Join(out, sep)
}

func (a *App) footer() string {
	if a.notice != "" {
		return " " + ansi.Truncate(a.notice, a.w-2, "…")
	}
	if a.flash != "" && time.Since(a.flashAt) < 6*time.Second {
		if a.flashErr {
			return " " + sErr.Render(ansi.Truncate(a.flash, a.w-2, "…"))
		}
		return " " + sAccent.Render(ansi.Truncate(a.flash, a.w-2, "…"))
	}
	if a.loadErr != nil {
		return " " + sErr.Render(ansi.Truncate(a.loadErr.Error(), a.w-2, "…"))
	}
	var hints []string
	if a.modal != nil {
		return ""
	}
	if len(a.marks) > 0 {
		hints = append(hints, fmt.Sprintf("%d marked", len(a.marks)), "space toggle", "esc clear")
	}
	if a.focusDetail || a.detailOpen || a.override != nil {
		hints = append(hints, "hjkl wbe {} gg G move", "/ n N search", "tab links", "enter open", "i note", "t label", "= est", "s status", "c close", "esc back")
	} else {
		switch a.views[a.active].(type) {
		case *memoriesView, *jobsView, *topicsView:
		default:
			hints = append(hints, "enter detail")
		}
		hints = append(hints, a.views[a.active].Hints()...)
		switch a.views[a.active].(type) {
		case *workflowsView, *memoriesView, *jobsView, *topicsView:
		default:
			hints = append(hints, "s status", "n note", "c close")
		}
		if _, ok := a.views[a.active].(*topicsView); !ok {
			hints = append(hints, "/ search")
		}
		hints = append(hints, "? keys")
	}
	return " " + ansi.Truncate(renderHints(hints), a.w-2, "…")
}

func renderHints(hs []string) string {
	out := make([]string, len(hs))
	for i, h := range hs {
		k, rest, _ := strings.Cut(h, " ")
		out[i] = sKey.Render(k) + " " + sDim.Render(rest)
	}
	return strings.Join(out, "  ")
}

func (a *App) viewIndex(name string) int {
	for i, v := range a.views {
		if v.Name() == name {
			return i
		}
	}
	return a.active
}

const herdrEvery = 3 // seconds between herdr pane polls

func (a *App) herdrPoll() tea.Cmd {
	if _, err := exec.LookPath("herdr"); err != nil {
		return nil
	}
	return pollHerdr()
}

const wheelLines = 3

// click switches to the tab under the pointer in the header, leaving any open detail.
func (a *App) click(m tea.Mouse) tea.Cmd {
	if m.Button != tea.MouseLeft || m.Y != 0 || a.modal != nil {
		return nil
	}
	for i, end := range a.tabEnds {
		if m.X < end {
			if m.X < 1 {
				return nil
			}
			a.help, a.focusDetail, a.detailOpen, a.override, a.history = false, false, false, nil, nil
			return a.switchTo(i)
		}
	}
	return nil
}

// wheel scrolls the text pane under the pointer (detail or Live ledger) and, anywhere else,
// moves the selection to the next or previous bead, like j/k in that view.
func (a *App) wheel(m tea.Mouse) tea.Cmd {
	d := 0
	switch m.Button {
	case tea.MouseWheelDown:
		d = 1
	case tea.MouseWheelUp:
		d = -1
	}
	if d == 0 || a.modal != nil || a.help {
		return nil
	}
	detailFull := (a.detailOpen || a.override != nil) && !a.split()
	if detailFull || (a.detailX >= 0 && m.X >= a.detailX) {
		a.detail.pg.Scroll(d * wheelLines)
		return nil
	}
	if lv, ok := a.views[a.active].(*liveView); ok && lv.paneX > 0 && m.X >= lv.paneX {
		lv.pg.Scroll(d * wheelLines)
		return nil
	}
	k := "j"
	if d < 0 {
		k = "k"
	}
	_, cmd := a.views[a.active].Update(a, tea.KeyPressMsg{Code: rune(k[0]), Text: k})
	return tea.Batch(cmd, a.detail.loadComments(a, a.selected()))
}
