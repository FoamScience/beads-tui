package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/dispatch"
	"github.com/FoamScience/beads-tui/internal/slurm"
	"github.com/FoamScience/beads-tui/internal/topic"
	"github.com/charmbracelet/x/ansi"
)

const (
	topicBarW = 10
	topicAsks = 4 // beads read at once
	spinEvery = 120 * time.Millisecond
)

var spinFrames = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

// topicRow is one line of the Topics tab; the cursor skips those without a key.
type topicRow struct {
	key   string
	text  string
	right string
	title bool // a section title, ruled off
	issue *bd.Issue
	jobs  []string // J goes to the first one still listed
}

// topicsView shows the progress of the topics the user typed. A model picks their beads and reads the
// steps; sessions, jobs and bead states come from what bt already polls.
type topicsView struct {
	topics  []*topic.Topic
	at      int
	rows    []topicRow
	cursor  int
	offset  int
	height  int
	loadErr error

	toMatch *topic.Topic // waits for the search index
	busy    *topic.Topic // being matched or read; one at a time
	doing   string
	failed  map[*topic.Topic]error

	noMeaning error // why the last match went by words alone

	unread   map[string]bool // beads of the running read without an answer yet
	toRead   int
	gotOne   bool // the running read has an answer
	readAt   time.Time
	spinning bool
	frame    int
}

type (
	topicPickMsg struct {
		t      *topic.Topic
		cands  []topic.Candidate
		answer string
		err    error

		noMeaning error // why beads were ranked by words alone
	}
	topicReadMsg struct {
		t      *topic.Topic
		is     *bd.Issue
		answer string
		err    error
	}
	topicSpinMsg struct{}
)

// askModel and rankMeaning are replaced in tests.
var (
	askModel    = func(prompt string) (string, error) { return dispatch.Ask(topic.Model, prompt) }
	rankMeaning = topic.Meaning
)

func newTopics() *topicsView {
	v := &topicsView{at: -1, failed: map[*topic.Topic]error{}} // none shown until the user picks one
	v.topics, v.loadErr = topic.Load()
	return v
}

func (a *App) topics() *topicsView { return a.views[a.viewIndex("Topics")].(*topicsView) }

func (v *topicsView) Name() string { return "Topics" }

func (v *topicsView) Activate(a *App) tea.Cmd {
	v.Rebuild(a)
	if a.jobs == nil {
		return nil
	}
	return a.jobsPoll()
}

func (v *topicsView) topic() *topic.Topic {
	if v.at < 0 || len(v.topics) == 0 {
		return nil
	}
	v.at = min(v.at, len(v.topics)-1)
	return v.topics[v.at]
}

// find starts matching a topic to beads, once the search index is there.
func (v *topicsView) find(a *App, t *topic.Topic) tea.Cmd {
	if t.Lane != "" {
		t.Beads = t.LaneBeads(a.snap)
		return tea.Batch(v.spin(), v.read(a, t))
	}
	v.busy, v.toMatch, v.doing = t, t, "finding beads"
	v.unread = nil
	delete(v.failed, t)
	v.Rebuild(a)
	return tea.Batch(v.spin(), v.match(a))
}

func (v *topicsView) match(a *App) tea.Cmd {
	t := v.toMatch
	if t == nil || a.search == nil {
		return nil
	}
	v.toMatch = nil
	var words []string
	for _, i := range a.search.rank(t.Name + " ") {
		words = append(words, a.search.ids[i])
	}
	pool, asked := t.Pool(a.snap), *t
	return func() tea.Msg {
		m := topicPickMsg{t: t, answer: "{}"}
		var meaning []string
		meaning, m.noMeaning = rankMeaning(asked.Name, pool)
		if m.cands = topic.Join(pool, words, meaning); len(m.cands) > 0 {
			m.answer, m.err = askModel(asked.PickPrompt(m.cands))
		}
		return m
	}
}

// read has the model read the open beads, each in a call of its own so that none is skipped; a closed
// bead needs no reading.
func (v *topicsView) read(a *App, t *topic.Topic) tea.Cmd {
	var beads []*bd.Issue
	var prompts []string
	for _, is := range a.topicBeads(t.Beads) {
		if is.Closed() {
			continue
		}
		var jobs strings.Builder
		for _, j := range a.beadsJobs(is.ID) {
			fmt.Fprintf(&jobs, "%s %s %s\n", j.ID, j.Word, jobName(j))
		}
		beads, prompts = append(beads, is), append(prompts, t.ReadPrompt(is, jobs.String()))
	}
	v.busy, v.doing = t, "reading steps"
	v.unread, v.toRead, v.gotOne = map[string]bool{}, len(beads), len(beads) == 0
	for _, is := range beads {
		v.unread[is.ID] = true
	}
	delete(v.failed, t)
	v.readAt = time.Now()
	if len(beads) == 0 {
		return v.finish(a, t)
	}
	v.Rebuild(a)
	cmds := []tea.Cmd{v.spin()}
	slots := make(chan struct{}, topicAsks)
	for i, is := range beads {
		cmds = append(cmds, func() tea.Msg {
			slots <- struct{}{}
			defer func() { <-slots }()
			answer, err := askModel(prompts[i])
			return topicReadMsg{t, is, answer, err}
		})
	}
	return tea.Batch(cmds...)
}

// finish ends a read; one that got nothing leaves the time of the last good one.
func (v *topicsView) finish(a *App, t *topic.Topic) tea.Cmd {
	v.busy = nil
	if v.gotOne {
		t.At = v.readAt
	}
	v.Rebuild(a)
	return v.keep(t)
}

// spin keeps one timer going while the model works, so the markers move.
func (v *topicsView) spin() tea.Cmd {
	if v.spinning {
		return nil
	}
	v.spinning = true
	return spinTick()
}

func spinTick() tea.Cmd {
	return tea.Tick(spinEvery, func(time.Time) tea.Msg { return topicSpinMsg{} })
}

func (v *topicsView) spinner() string {
	return sWarn.Render(string(spinFrames[v.frame%len(spinFrames)]))
}

func (a *App) beadsJobs(id string) []*slurm.Job {
	if a.jobs == nil {
		return nil
	}
	var out []*slurm.Job
	for _, j := range a.jobs.all {
		if j.Link.Bead == id {
			out = append(out, j)
		}
	}
	slices.SortFunc(out, func(x, y *slurm.Job) int { return strings.Compare(padLeft(x.ID, 12), padLeft(y.ID, 12)) })
	return out
}

func (v *topicsView) Msg(a *App, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case topicPickMsg:
		v.noMeaning = msg.noMeaning
		if msg.err == nil {
			msg.err = msg.t.Pick(msg.cands, msg.answer)
		}
		if msg.err != nil {
			return v.fail(a, msg.t, msg.err)
		}
		return tea.Batch(v.keep(msg.t), v.read(a, msg.t))
	case topicReadMsg:
		t, is := msg.t, msg.is
		t.Unwarn(is.ID)
		if msg.err == nil {
			msg.err = t.Read(is, msg.answer)
		}
		if msg.err != nil { // its old steps stay
			t.Warn(is.ID, "not read, "+msg.err.Error())
		} else {
			v.gotOne = true
		}
		delete(v.unread, is.ID)
		if len(v.unread) == 0 {
			return v.finish(a, t)
		}
		v.Rebuild(a)
	case topicSpinMsg:
		if v.spinning = v.busy != nil; !v.spinning {
			return nil
		}
		v.frame++
		if a.views[a.active] == View(v) {
			v.Rebuild(a)
		}
		return spinTick()
	}
	return nil
}

func (v *topicsView) fail(a *App, t *topic.Topic, err error) tea.Cmd {
	v.busy, v.failed[t] = nil, err
	v.Rebuild(a)
	return nil
}

// keep writes the file when the changed topic is a saved one.
func (v *topicsView) keep(t *topic.Topic) tea.Cmd {
	if !t.Saved {
		return nil
	}
	return v.save()
}

func (v *topicsView) save() tea.Cmd {
	if v.loadErr != nil {
		return flashErr(fmt.Errorf("not saved, the topics file could not be read: %w", v.loadErr))
	}
	if err := topic.Save(v.topics); err != nil {
		return flashErr(err)
	}
	return nil
}

// topicSteps are the bead's steps as last read; closing the bead completes them.
func topicSteps(t *topic.Topic, is *bd.Issue) []topic.Step {
	steps := slices.Clone(t.Steps[is.ID])
	if is.Closed() {
		for i := range steps {
			steps[i].State = topic.Done
		}
		if len(steps) == 0 {
			steps = []topic.Step{{Text: "closed", State: topic.Done}}
		}
	}
	return steps
}

func countDone(steps []topic.Step) (n int) {
	for _, s := range steps {
		if s.State == topic.Done {
			n++
		}
	}
	return n
}

func (v *topicsView) Rebuild(a *App) {
	keep := ""
	if v.cursor < len(v.rows) {
		keep = v.rows[v.cursor].key
	}
	v.rows = nil
	if t := v.topic(); t != nil && t.Lane != "" {
		t.Beads = t.LaneBeads(a.snap)
		v.buildLane(a, t)
	} else if t != nil {
		v.build(a, t)
	}
	at := slices.IndexFunc(v.rows, func(r topicRow) bool { return r.key != "" && r.key == keep })
	if at < 0 {
		at = clamp(v.cursor, 0, max(len(v.rows)-1, 0))
	}
	v.cursor = at
	if len(v.rows) > 0 && v.rows[at].key == "" && !v.step(1) {
		v.step(-1)
	}
}

func (v *topicsView) section(title string) {
	if len(v.rows) > 0 {
		v.rows = append(v.rows, topicRow{})
	}
	v.rows = append(v.rows, topicRow{title: true, text: sSection.Render(title)})
}

func (v *topicsView) build(a *App, t *topic.Topic) {
	beads := a.topicBeads(t.Beads)
	var now []topicRow
	for _, is := range beads {
		now = append(now, a.topicNow(t, is)...)
	}
	if len(now) > 0 {
		v.section("NOW")
		v.rows = append(v.rows, now...)
	}
	if len(beads) > 0 {
		v.section("STEPS")
	}
	for _, is := range beads {
		v.beadRows(a, t, is, "")
	}
	v.watch(a, t)
	if maybe := a.topicBeads(t.Maybe); len(maybe) > 0 {
		v.section("MAYBE RELATED, not counted")
		for _, is := range maybe {
			v.rows = append(v.rows, topicRow{key: "maybe " + is.ID, issue: is, right: sDim.Render("+ add"),
				text: glyph(a.snap, is) + " " + sDim.Render(a.shortID(is.ID)) + " " + is.Title})
		}
	}
}

// beadRows are a bead with its count of steps and, while it is open, the steps.
func (v *topicsView) beadRows(a *App, t *topic.Topic, is *bd.Issue, indent string) {
	steps := topicSteps(t, is)
	right := sDim.Render("not read")
	if len(steps) > 0 {
		right = fmt.Sprintf("%d/%d steps", countDone(steps), len(steps))
	}
	if v.busy == t && v.unread[is.ID] {
		right = v.spinner() + " " + right
	}
	if bs := a.snap.Blockers(is); len(bs) > 0 && !is.Closed() {
		right = sErr.Render("blocked by "+a.shortID(bs[0].ID)) + "  " + right
	}
	v.rows = append(v.rows, topicRow{key: "bead " + is.ID, issue: is, right: right,
		text: indent + glyph(a.snap, is) + " " + sBold.Render(a.shortID(is.ID)) + " " + is.Title})
	if is.Closed() {
		return
	}
	for i, s := range steps {
		v.rows = append(v.rows, topicRow{key: fmt.Sprintf("step %s %d", is.ID, i), issue: is, jobs: s.Jobs,
			text: indent + "    " + stepMark(s.State) + " " + s.Text, right: a.stepProof(s)})
	}
}

func (v *topicsView) watch(a *App, t *topic.Topic) {
	watch := slices.DeleteFunc(slices.Clone(t.Watch), func(w string) bool {
		id, _, _ := strings.Cut(w, ": ")
		is := a.snap.ByID[id]
		return is == nil || is.Closed()
	})
	if len(watch) > 0 {
		v.section("WATCH")
		for _, w := range watch {
			v.rows = append(v.rows, topicRow{key: "watch " + w, text: sWarn.Render(icBlocked) + " " + strings.TrimPrefix(w, a.prefix)})
		}
	}
}

func (a *App) topicBeads(ids []string) []*bd.Issue {
	var out []*bd.Issue
	for _, id := range ids {
		if is := a.snap.ByID[id]; is != nil {
			out = append(out, is)
		}
	}
	return out
}

// topicNow is the bead's session with what it does, then its live jobs; nothing for a bead at rest.
func (a *App) topicNow(t *topic.Topic, is *bd.Issue) []topicRow {
	var running, waiting []*slurm.Job
	for _, j := range a.beadsJobs(is.ID) {
		switch {
		case !j.Queued():
		case j.State == slurm.Running:
			running = append(running, j)
		default:
			waiting = append(waiting, j)
		}
	}
	if is.Closed() || is.Status != "in_progress" && len(running)+len(waiting) == 0 {
		return nil
	}
	mark, right := sDim.Render("·"), sDim.Render("no session")
	if len(sessions(is)) > 0 && a.herdr != nil {
		mark, right = sDim.Render(icEnded), sDim.Render("session ended")
		if p, ok := a.agentOf(is); ok {
			g, _, st := p.badge()
			mark, right = cellStyles[st](g), cellStyles[st](p.Status)
		}
	}
	text := t.Now[is.ID]
	if text == "" {
		text = is.Title
	}
	rows := []topicRow{{key: "now " + is.ID, issue: is, text: mark + " " + sBold.Render(a.shortID(is.ID)) + " " + text, right: right}}
	now := time.Now()
	for _, j := range running {
		rows = append(rows, topicRow{key: "job " + j.ID, jobs: []string{j.ID},
			text: "    " + jobIcon(j) + " " + sDim.Render(j.ID) + " " + jobName(j), right: jobTime(j, now)})
	}
	for _, c := range jobChains(waiting) {
		ids, names := make([]string, len(c)), make([]string, len(c))
		for i, j := range c {
			ids[i], names[i] = j.ID, jobName(j)
		}
		rows = append(rows, topicRow{key: "job " + ids[0], jobs: ids,
			text: "    " + jobIcon(c[0]) + " " + sDim.Render(strings.Join(ids, " → ")) + " " + strings.Join(names, ", ")})
	}
	return rows
}

// jobChains strings waiting jobs together, each behind the one it waits on; a fork starts a new chain.
func jobChains(jobs []*slurm.Job) [][]*slurm.Job {
	used := map[string]bool{}
	next := func(id string) *slurm.Job {
		for _, j := range jobs {
			if !used[j.ID] && slices.Contains(j.Deps, id) {
				return j
			}
		}
		return nil
	}
	follow := func(j *slurm.Job) (c []*slurm.Job) {
		for ; j != nil; j = next(j.ID) {
			used[j.ID] = true
			c = append(c, j)
		}
		return c
	}
	var out [][]*slurm.Job
	for _, j := range jobs {
		behind := slices.ContainsFunc(jobs, func(o *slurm.Job) bool { return slices.Contains(j.Deps, o.ID) })
		if !behind && !used[j.ID] {
			out = append(out, follow(j))
		}
	}
	for _, j := range jobs {
		if !used[j.ID] {
			out = append(out, follow(j))
		}
	}
	return out
}

func stepMark(state string) string {
	switch state {
	case topic.Done:
		return sOK.Render("✓")
	case topic.Doing:
		return sWarn.Render(icWorking)
	}
	return sDim.Render("·")
}

// stepProof is the commit or the jobs behind a step, the jobs with their state as it is now.
func (a *App) stepProof(s topic.Step) string {
	var out []string
	if s.Evidence != "" {
		out = append(out, sDim.Render(ansi.Truncate(s.Evidence, 14, "…")))
	}
	for i, id := range s.Jobs {
		if i == 2 {
			out = append(out, sDim.Render(fmt.Sprintf("+%d", len(s.Jobs)-i)))
			break
		}
		mark := ""
		if a.jobs != nil && a.jobs.byID[id] != nil {
			mark = jobIcon(a.jobs.byID[id]) + " "
		}
		out = append(out, mark+sDim.Render(id))
	}
	return strings.Join(out, " ")
}

func (v *topicsView) current() topicRow {
	if v.cursor < 0 || v.cursor >= len(v.rows) {
		return topicRow{}
	}
	return v.rows[v.cursor]
}

func (v *topicsView) Selected() *bd.Issue { return v.current().issue }

func (v *topicsView) step(d int) bool {
	for i := v.cursor + d; i >= 0 && i < len(v.rows); i += d {
		if v.rows[i].key != "" {
			v.cursor = i
			return true
		}
	}
	return false
}

func (v *topicsView) move(n int) {
	for range abs(n) {
		if !v.step(n / abs(n)) {
			return
		}
	}
}

func (v *topicsView) show(a *App, i int) {
	v.at, v.cursor, v.offset, v.rows = i, 0, 0, nil
	v.Rebuild(a)
}

func (v *topicsView) Update(a *App, k tea.KeyPressMsg) (bool, tea.Cmd) {
	t, r := v.topic(), v.current()
	page := max(v.height/2, 1)
	switch key := k.String(); key {
	case "j", "down":
		v.move(1)
	case "k", "up":
		v.move(-1)
	case "ctrl+d", "pgdown":
		v.move(page)
	case "ctrl+u", "pgup":
		v.move(-page)
	case "home":
		v.move(-len(v.rows))
	case "G", "end":
		v.move(len(v.rows))
	case "/":
		return true, v.ask(a)
	case "[", "]":
		if n := len(v.topics); n > 0 {
			d := 1
			if key == "[" {
				d = n - 1
			}
			v.show(a, (max(v.at, 0)+d)%n)
		}
	case "r", "p", "+", "-", "s", "D":
		if t == nil {
			return true, flash("no topic shown, / picks or starts one")
		}
		return true, v.change(a, t, r, key)
	case "J":
		return true, v.openJob(a, r)
	case "enter":
		if r.issue == nil && len(r.jobs) > 0 {
			return true, v.openJob(a, r)
		}
		return false, nil
	default:
		return false, nil
	}
	return true, nil
}

func (v *topicsView) openJob(a *App, r topicRow) tea.Cmd {
	if a.jobs == nil || len(r.jobs) == 0 {
		return flash("no job on this line")
	}
	for _, id := range r.jobs {
		if a.jobs.byID[id] != nil {
			return a.openJob(id)
		}
	}
	return flash("job " + r.jobs[0] + " is no longer listed")
}

// ask lists the topics there are, narrowed by what is typed, with the typed text as a new one below them.
func (v *topicsView) ask(a *App) tea.Cmd {
	const newTopic = "new "
	m := newPicker("Topic: pick one or type a new one, optionally with a repo first", nil, func(picked string) tea.Cmd {
		if typed, ok := strings.CutPrefix(picked, newTopic); ok {
			return v.start(a, typed)
		}
		if i := slices.IndexFunc(v.topics, func(t *topic.Topic) bool { return t.Typed() == picked }); i >= 0 {
			v.show(a, i)
		}
		return nil
	})
	m.input.Placeholder = "particode neighbour-loop fusion"
	m.rank = func(q string) []int {
		q = strings.Join(strings.Fields(q), " ")
		m.options = nil
		known := false
		for _, t := range v.topics {
			typed := t.Typed()
			known = known || strings.EqualFold(typed, q)
			if strings.Contains(strings.ToLower(typed), strings.ToLower(q)) {
				label := typed + "  " + sDim.Render(v.summary(a, t))
				m.options = append(m.options, option{typed, label})
			}
		}
		if q != "" && !known {
			m.options = append(m.options, option{newTopic + q, sAccent.Render("+ new topic ") + q})
		}
		all := make([]int, len(m.options))
		for i := range all {
			all[i] = i
		}
		return all
	}
	m.filter()
	a.modal = m
	return nil
}

func (v *topicsView) summary(a *App, t *topic.Topic) string {
	done, total := 0, 0
	for _, is := range a.topicBeads(t.Beads) {
		steps := topicSteps(t, is)
		done, total = done+countDone(steps), total+len(steps)
	}
	out := fmt.Sprintf("%d/%d steps", done, total)
	if !t.Saved {
		out += ", not saved"
	}
	return out
}

func (v *topicsView) start(a *App, typed string) tea.Cmd {
	t := topic.Parse(typed, topic.Repos(a.snap), topic.Lanes(a.snap))
	if i := slices.IndexFunc(v.topics, func(o *topic.Topic) bool { return strings.EqualFold(o.Typed(), t.Typed()) }); i >= 0 {
		v.show(a, i)
		return nil
	}
	if v.busy != nil {
		return flash("still " + v.doing + " for " + v.busy.Name)
	}
	v.topics = append(v.topics, t)
	v.show(a, len(v.topics)-1)
	return v.find(a, t)
}

// change handles the keys that alter the topic or read it again.
func (v *topicsView) change(a *App, t *topic.Topic, r topicRow, key string) tea.Cmd {
	if v.busy != nil && key != "s" {
		return flash("still " + v.doing + " for " + v.busy.Name)
	}
	switch key {
	case "r":
		return v.find(a, t)
	case "s":
		t.Saved = !t.Saved
		said := "topic saved"
		if !t.Saved {
			said = "topic no longer saved, it goes when bt quits"
		}
		return tea.Batch(flash(said), v.save())
	case "p":
		opts := []option{{"", "any repo"}}
		for _, repo := range topic.Repos(a.snap) {
			opts = append(opts, option{repo, repo})
		}
		a.modal = newPicker("Repo of "+t.Name, opts, func(repo string) tea.Cmd {
			t.Repo, t.Beads = repo, slices.Clone(t.Added)
			return v.find(a, t)
		})
	case "+":
		add := func(id string) tea.Cmd {
			if a.snap.ByID[id] == nil {
				return flash("no bead " + id)
			}
			if v.busy != nil {
				return flash("still " + v.doing + " for " + v.busy.Name)
			}
			t.Add(id)
			return tea.Batch(v.keep(t), v.read(a, t))
		}
		if r.issue != nil && slices.Contains(t.Maybe, r.issue.ID) {
			return add(r.issue.ID)
		}
		a.modal = a.issuePicker("Add a bead to "+t.Name, add)
	case "-":
		if r.issue == nil {
			return flash("select a bead first")
		}
		t.Drop(r.issue.ID)
		v.Rebuild(a)
		return tea.Batch(flash(a.shortID(r.issue.ID)+" dropped from the topic"), v.keep(t))
	case "D":
		a.modal = newConfirm("Forget the topic "+t.Name+"? Its beads stay as they are.", func() tea.Cmd {
			v.topics = slices.DeleteFunc(v.topics, func(o *topic.Topic) bool { return o == t })
			v.show(a, -1)
			return v.keep(t)
		})
	}
	return nil
}

func (v *topicsView) Hints() []string {
	return []string{"/ topics, new", "r read again", "p repo", "+/- bead", "R session", "J job", "s save", "D forget", "[/] topic"}
}

// progress says what the model is at, with the beads read so far.
func (v *topicsView) progress() string {
	if len(v.unread) == 0 {
		return v.doing + "…"
	}
	return fmt.Sprintf("%s, bead %d/%d done", v.doing, v.toRead-len(v.unread), v.toRead)
}

func (v *topicsView) chips(a *App, t *topic.Topic) []string {
	var out []string
	if v.busy == t {
		out = append(out, v.spinner()+" "+sWarn.Render(v.progress()))
	}
	if t.Repo != "" {
		out = append(out, sDim.Render(icDir)+" "+t.Repo)
	}
	if t.Lane != "" {
		out = append(out, sDim.Render(icLane)+" "+t.Lane)
	}
	beads := a.topicBeads(t.Beads)
	var done, total, closed, working, running, waiting, changed int
	for _, is := range beads {
		steps := topicSteps(t, is)
		done, total = done+countDone(steps), total+len(steps)
		if is.Closed() {
			closed++
		} else if !t.At.IsZero() && is.UpdatedAt.After(t.At) {
			changed++
		}
		if p, ok := a.agentOf(is); ok && p.Status == "working" {
			working++
		}
		for _, j := range a.beadsJobs(is.ID) {
			switch {
			case !j.Queued():
			case j.State == slurm.Running:
				running++
			default:
				waiting++
			}
		}
	}
	if total > 0 {
		out = append(out, fmt.Sprintf("%s %d/%d steps", progressBar(done, total, topicBarW), done, total))
	}
	if len(beads) > 0 && t.Lane == "" {
		out = append(out, fmt.Sprintf("%s %d/%d closed", sDim.Render(icBeads), closed, len(beads)))
	}
	if len(beads) > 0 {
		out = append(out,
			sWarn.Render(icWorking)+fmt.Sprintf(" %d working", working))
	}
	if t.Lane != "" {
		recent, open, now := 0, 0, time.Now()
		for _, is := range a.snap.Issues {
			switch {
			case topic.ClosedLately(is, t.Lane, now):
				recent++
			case is.Status == "open" && topic.InLane(is, t.Lane):
				open++
			}
		}
		out = append(out, sOK.Render("✓")+fmt.Sprintf(" %d closed in %s", recent, age(now.Add(-topic.Recent))), fmt.Sprintf("○ %d open", open))
	}
	if running+waiting > 0 {
		out = append(out, sDim.Render(tabIcons["Jobs"])+" "+stateCount(slurm.Running, running)+" "+stateCount(slurm.Pending, waiting))
	}
	if !t.At.IsZero() {
		out = append(out, sDim.Render("read "+age(t.At)))
	}
	if changed > 0 {
		out = append(out, sWarn.Render(fmt.Sprintf("%d changed since", changed)))
	}
	if v.noMeaning != nil {
		out = append(out, sWarn.Render("matched by words only"))
	}
	if !t.Saved {
		out = append(out, sDim.Render("not saved"))
	}
	if len(v.topics) > 1 {
		out = append(out, sDim.Render(fmt.Sprintf("topic %d/%d", v.at+1, len(v.topics))))
	}
	return out
}

func (v *topicsView) Render(a *App, w, h int) string {
	t := v.topic()
	if t == nil {
		text := "  no topic yet: / and type one, e.g. particode neighbour-loop fusion, or what bugs lane is up to now"
		if n := len(v.topics); n > 0 {
			text = fmt.Sprintf("  no topic shown: / picks one of %d or starts a new one, [/] steps through them", n)
		}
		return "\n" + ansi.Truncate(sDim.Render(text), w, "…")
	}
	top := cards(w, 4, card{sBold.Render(t.Name), v.chips(a, t)})
	if err := v.failed[t]; err != nil {
		top = append(top, ansi.Truncate(" "+sErr.Render(err.Error())+sDim.Render("  r tries again"), w, "…"))
	}
	h = max(h-len(top), 1)
	v.height = h
	out := strings.Join(top, "\n") + "\n"
	if len(v.rows) == 0 {
		text := "no bead matches; + adds one by hand"
		if v.busy == t {
			text = v.progress()
		}
		return out + ansi.Truncate(sDim.Render("  "+text), w, "…")
	}
	if v.cursor < v.offset {
		v.offset = v.cursor
	}
	for v.offset > 0 && v.rows[v.offset-1].key == "" {
		v.offset-- // a section's title stays with its first line
	}
	if v.cursor >= v.offset+h {
		v.offset = v.cursor - h + 1
	}
	v.offset = clamp(v.offset, 0, max(len(v.rows)-h, 0))
	lines := make([]string, 0, h)
	for i := v.offset; i < min(v.offset+h, len(v.rows)); i++ {
		lines = append(lines, renderTopicRow(v.rows[i], i == v.cursor, w))
	}
	return out + strings.Join(lines, "\n")
}

func renderTopicRow(r topicRow, sel bool, w int) string {
	if r.text == "" {
		return ""
	}
	marker := "  "
	if sel {
		marker = sAccent.Render("▸ ")
	}
	right := r.right
	if right != "" {
		right = " " + ansi.Truncate(right, w/2, "…")
	}
	text := ansi.Truncate(r.text, max(w-2-lipgloss.Width(right), 1), "…")
	if sel {
		text = sSel.Render(text)
	}
	gap := max(w-2-lipgloss.Width(text)-lipgloss.Width(right), 0)
	if r.title && gap > 1 {
		return marker + text + " " + rule(gap-1)
	}
	return marker + text + strings.Repeat(" ", gap) + right
}
