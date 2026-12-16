package ui

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/slurm"
	"github.com/charmbracelet/x/ansi"
)

const (
	failuresShown = 5 // rows of the failed strip before it folds
	jobIndentMax  = 8 // nesting levels drawn; a longer chain stays at this depth
	jobWordW      = 10
	jobTimeW      = 6
)

// jobRow is one line of the Jobs tab: a blank, a title, a bead (or session, or unlinked) header, a
// job, or a fold of finished jobs.
type jobRow struct {
	key   string // identity across rebuilds; "" for lines the cursor skips
	lane  bool   // a lane header
	text  string
	right string
	fold  string    // the fold enter toggles here
	issue *bd.Issue // of a bead header
	job   *slurm.Job
	depth int      // how deep the job nests under the ones it waits on
	waits []string // jobs it waits on elsewhere
	strip int      // in the failed strip: how often the job name failed
}

type jobsView struct {
	rows     []jobRow
	cursor   int
	offset   int
	height   int
	idW      int
	expanded map[string]bool
}

func newJobs() *jobsView { return &jobsView{expanded: map[string]bool{}} }

func (v *jobsView) Name() string { return "Jobs" }

func (v *jobsView) Activate(a *App) tea.Cmd { return tea.Batch(a.jobsPoll(), a.seeFailures()) }

func (v *jobsView) Rebuild(a *App) {
	a.jobs.link(a)
	keep := v.current().key
	v.rows = nil
	v.idW = 0
	for _, j := range a.jobs.all {
		v.idW = max(v.idW, len(j.ID))
	}
	v.addFailures(a.jobs.failures)
	for _, l := range slurm.Tree(a.jobs.all) {
		v.addLane(a, l)
	}
	at := slices.IndexFunc(v.rows, func(r jobRow) bool { return r.key != "" && r.key == keep })
	if at < 0 {
		at = clamp(v.cursor, 0, max(len(v.rows)-1, 0))
	}
	v.cursor = at
	v.settle()
}

func (v *jobsView) addFailures(fs []slurm.Failure) {
	if len(fs) == 0 {
		return
	}
	const fold = "failures"
	v.rows = append(v.rows, jobRow{text: sErr.Render("failed in the last 24 h, no success since"), right: sErr.Render(fmt.Sprint(len(fs)))})
	shown := fs
	if len(fs) > failuresShown && !v.expanded[fold] {
		shown = fs[:failuresShown]
	}
	for _, f := range shown {
		v.rows = append(v.rows, jobRow{key: "failed " + f.Job.ID, job: f.Job, strip: f.Count})
	}
	if len(fs) > failuresShown {
		text := fmt.Sprintf("+%d more", len(fs)-failuresShown)
		if v.expanded[fold] {
			text = "show fewer"
		}
		v.rows = append(v.rows, jobRow{key: fold, fold: fold, text: foldMark(v.expanded[fold]) + sErr.Render(text)})
	}
}

func foldMark(open bool) string {
	if open {
		return sDim.Render("▾ ")
	}
	return sDim.Render("▹ ")
}

func (v *jobsView) addLane(a *App, l *slurm.Lane) {
	var counts []string
	if l.Running > 0 {
		counts = append(counts, sBlue.Render(fmt.Sprintf("%d running", l.Running)))
	}
	if l.Waiting > 0 {
		counts = append(counts, sRule.Render(fmt.Sprintf("%d waiting", l.Waiting)))
	}
	if len(v.rows) > 0 {
		v.rows = append(v.rows, jobRow{})
	}
	v.rows = append(v.rows, jobRow{lane: true, text: sSection.Render(l.Name), right: strings.Join(counts, " ")})
	for _, g := range l.Groups {
		v.addGroup(a, g)
	}
}

// addGroup lists a bead's live jobs and its finished ones behind a fold; a bead with only finished
// jobs is that fold's own line.
func (v *jobsView) addGroup(a *App, g *slurm.Group) {
	id := groupKey(g)
	head := jobRow{key: "group " + id, issue: a.snap.Find(g.Bead), text: v.groupTitle(a, g)}
	if g.Guessed() {
		head.right = sDim.Render("guessed")
	}
	if len(g.Live) == 0 {
		head.fold = id
		head.text = foldMark(v.expanded[id]) + head.text
		head.right = strings.TrimSpace(head.right + " " + doneText(g.Done))
	}
	v.rows = append(v.rows, head)
	var add func(ns []*slurm.Node, depth int)
	add = func(ns []*slurm.Node, depth int) {
		for _, n := range ns {
			v.rows = append(v.rows, jobRow{key: "job " + n.Job.ID, job: n.Job, depth: depth, waits: n.Waits})
			add(n.Kids, depth+1)
		}
	}
	add(g.Live, 0)
	if len(g.Done) == 0 {
		return
	}
	if len(g.Live) > 0 {
		v.rows = append(v.rows, jobRow{key: "done " + id, fold: id, text: "  " + foldMark(v.expanded[id]) + doneText(g.Done)})
	}
	if v.expanded[id] {
		for _, j := range g.Done {
			v.rows = append(v.rows, jobRow{key: "job " + j.ID, job: j})
		}
	}
}

func groupKey(g *slurm.Group) string { return g.Lane + "|" + g.Bead + "|" + g.Session }

func (v *jobsView) groupTitle(a *App, g *slurm.Group) string {
	if is := a.snap.Find(g.Bead); is != nil {
		return glyph(a.snap, is) + " " + sBold.Render(a.shortID(is.ID)) + " " + is.Title
	}
	switch {
	case g.Bead != "":
		return sBold.Render(a.shortID(g.Bead)) + sDim.Render(" not in the DB")
	case g.Session != "":
		_, label, _ := a.sessionBadge(g.Session)
		return "session " + label + sWarn.Render(", bead unclear")
	}
	return sDim.Render("unlinked")
}

func doneText(done []*slurm.Job) string {
	n, expected := map[slurm.State]int{}, 0
	for _, j := range done {
		if j.FailedAsExpected() {
			expected++
			continue
		}
		n[j.State]++
	}
	out := sOK.Render(fmt.Sprintf("%d done", n[slurm.Completed]))
	for _, s := range []struct {
		st   slurm.State
		word string
	}{{slurm.Failed, "failed"}, {slurm.Cancelled, "cancelled"}, {slurm.Requeued, "requeued"}} {
		if n[s.st] > 0 {
			out += sDim.Render(", ") + jobStyle(s.st).Render(fmt.Sprintf("%d %s", n[s.st], s.word))
		}
	}
	if expected > 0 {
		out += sDim.Render(fmt.Sprintf(", %d failed as expected", expected))
	}
	return out
}

func (v *jobsView) current() jobRow {
	if v.cursor < 0 || v.cursor >= len(v.rows) {
		return jobRow{}
	}
	return v.rows[v.cursor]
}

func (v *jobsView) Selected() *bd.Issue { return v.current().issue }

// settle moves the cursor off a line it cannot rest on.
func (v *jobsView) settle() {
	if v.current().key == "" && !v.step(1) {
		v.step(-1)
	}
}

// step moves the cursor to the next selectable line in a direction, if there is one.
func (v *jobsView) step(d int) bool {
	for i := v.cursor + d; i >= 0 && i < len(v.rows); i += d {
		if v.rows[i].key != "" {
			v.cursor = i
			return true
		}
	}
	return false
}

func (v *jobsView) move(n int) {
	for range abs(n) {
		if !v.step(n / abs(n)) {
			return
		}
	}
}

// jumpLane moves to the first line of the next or previous lane.
func (v *jobsView) jumpLane(d int) {
	i := v.cursor
	for d < 0 && i > 0 && !v.rows[i].lane {
		i--
	}
	for i += d; i >= 0 && i < len(v.rows); i += d {
		if v.rows[i].lane {
			v.cursor = i
			v.step(1)
			return
		}
	}
}

func (v *jobsView) Update(a *App, k tea.KeyPressMsg) (bool, tea.Cmd) {
	page := max(v.height-2, 2)
	r := v.current()
	switch k.String() {
	case "j", "down":
		v.move(1)
	case "k", "up":
		v.move(-1)
	case "ctrl+d", "pgdown":
		v.move(page / 2)
	case "ctrl+u", "pgup":
		v.move(-page / 2)
	case "home":
		v.cursor = 0
		v.settle()
	case "G", "end":
		v.cursor = max(len(v.rows)-1, 0)
		v.settle()
	case "]":
		v.jumpLane(1)
	case "[":
		v.jumpLane(-1)
	case "enter":
		switch {
		case r.fold != "":
			v.expanded[r.fold] = !v.expanded[r.fold]
			v.Rebuild(a)
		case r.strip > 0:
			return true, v.reveal(a, r.job.ID)
		default:
			return false, nil
		}
	case "w":
		return true, v.jumpToWaited(a, r)
	default:
		return false, nil
	}
	return true, nil
}

// jumpToWaited selects the job the selected one waits on, asking which when there are several.
func (v *jobsView) jumpToWaited(a *App, r jobRow) tea.Cmd {
	if r.job == nil || len(r.job.Deps) == 0 {
		return flash("this job waits on no other")
	}
	if len(r.job.Deps) == 1 {
		return v.reveal(a, r.job.Deps[0])
	}
	var opts []option
	for _, id := range r.job.Deps {
		opts = append(opts, option{id, jobRef(a, id)})
	}
	a.modal = newPicker("Job "+r.job.ID+" waits on", opts, func(id string) tea.Cmd { return v.reveal(a, id) })
	return nil
}

// reveal selects a job in the tree, opening the fold that hides it.
func (v *jobsView) reveal(a *App, id string) tea.Cmd {
	j := a.jobs.byID[id]
	if j == nil {
		return flash("job " + id + " is no longer listed")
	}
	find := func() bool {
		i := slices.IndexFunc(v.rows, func(r jobRow) bool { return r.key == "job "+id })
		if i >= 0 {
			v.cursor = i
		}
		return i >= 0
	}
	if find() {
		return nil
	}
	g := slurm.Group{Lane: j.Lane, Bead: j.Link.Bead}
	if g.Bead == "" {
		g.Session = j.Link.Session
	}
	v.expanded[groupKey(&g)] = true
	v.Rebuild(a)
	find()
	return nil
}

func (v *jobsView) Hints() []string {
	return []string{"enter unfold", "w waited-on job", "[/] lane", "r reload"}
}

func jobStyle(s slurm.State) lipgloss.Style {
	switch s {
	case slurm.Running:
		return sBlue
	case slurm.Waiting, slurm.Ended:
		return sRule.Faint(true)
	case slurm.Requeued:
		return lipgloss.NewStyle().Foreground(cMagenta)
	case slurm.Completed:
		return sOK
	case slurm.Failed:
		return sErr
	case slurm.Cancelled:
		return sWarn
	}
	return sRule
}

var jobGlyph = map[slurm.State]string{
	slurm.Running: icWorking, slurm.Pending: icWaitBg, slurm.Waiting: "⋯", slurm.Requeued: "↻", slurm.Ended: "·",
	slurm.Completed: "✓", slurm.Failed: "✗", slurm.Cancelled: "⊘",
}

// jobName is the job's name on one line, with the home directory shortened.
func jobName(j *slurm.Job) string {
	s := strings.Join(strings.Fields(ansi.Strip(j.Name)), " ")
	if home, err := os.UserHomeDir(); err == nil {
		s = strings.ReplaceAll(s, home+"/", "~/")
	}
	return s
}

func jobRef(a *App, id string) string {
	if j := a.jobs.byID[id]; j != nil {
		return id + " (" + jobName(j) + ")"
	}
	return id
}

// jobSpan is a duration in at most jobTimeW cells.
func jobSpan(d time.Duration) string {
	s := int(d.Seconds())
	switch {
	case s <= 0:
		return "—"
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	case s < 24*3600:
		return fmt.Sprintf("%dh%02dm", s/3600, s/60%60)
	}
	return fmt.Sprintf("%dd%02dh", s/86400, s/3600%24)
}

// jobTime is the time a job's row shows: queue time while it could start, nothing while it waits on
// another job or is held, else run time.
func jobTime(j *slurm.Job, now time.Time) string {
	switch {
	case j.State == slurm.Waiting, j.Start.IsZero() && j.End.IsZero() && j.Eligible.IsZero():
		return ""
	case j.Start.IsZero() && j.End.IsZero():
		return jobSpan(j.QueueTime(now))
	}
	return jobSpan(j.RunTime(now))
}

func (v *jobsView) Render(a *App, w, h int) string {
	top := cards(w, 4, card{chips: v.chips(a)})
	h -= len(top)
	v.height = h
	out := strings.Join(top, "\n") + "\n"
	if len(v.rows) == 0 {
		return out + sDim.Render("\n  "+a.jobs.emptyText())
	}
	lw := w
	if w >= splitMinWidth {
		lw = w * 3 / 5
	}
	if v.cursor < v.offset {
		v.offset = v.cursor
	}
	// keep the headers above the first job of a lane in view
	for v.offset > 0 && v.cursor-v.offset < 2 && v.rows[v.offset].key != "" {
		v.offset--
	}
	if v.cursor >= v.offset+h {
		v.offset = v.cursor - h + 1
	}
	v.offset = clamp(v.offset, 0, max(len(v.rows)-h, 0))
	now := time.Now()
	lines := make([]string, h)
	for i := range lines {
		if at := v.offset + i; at < len(v.rows) {
			lines[i] = v.renderRow(a, v.rows[at], at == v.cursor, lw, now)
		}
	}
	if lw < w {
		pane := v.pane(a, w-lw-3, now)
		for i := range lines {
			r := ""
			if i < len(pane) {
				r = pane[i]
			}
			lines[i] = padRight(lines[i], lw) + " " + sRule.Render("│") + " " + r
		}
	}
	return out + strings.Join(lines, "\n")
}

// emptyText says why there is no job to list.
func (s *jobStore) emptyText() string {
	switch {
	case s.board.QueueAt.IsZero() && s.queueErr != nil:
		return "the queue is unavailable"
	case s.board.QueueAt.IsZero():
		return "reading the queue…"
	case s.historyAt.IsZero() && s.historyErr != nil:
		return "no jobs queued; finished jobs are unavailable"
	case s.historyAt.IsZero():
		return "no jobs queued; reading the finished ones…"
	}
	return "no jobs in the last 24 h"
}

// readError tells of a failing read, and since when what it shows is out of date.
func readError(what string, last time.Time, err error) string {
	state := " unavailable: "
	if !last.IsZero() {
		state = " not updated since " + last.Format(time.TimeOnly) + ": "
	}
	return sErr.Render(what + state + err.Error())
}

// chips is the header: failing reads, the whole card's load and the jobs holding it, then the queue.
func (v *jobsView) chips(a *App) []string {
	s := a.jobs
	var out []string
	if s.queueErr != nil {
		out = append(out, readError("queue", s.board.QueueAt, s.queueErr))
	}
	if s.historyErr != nil {
		out = append(out, readError("finished jobs", s.historyAt, s.historyErr))
	}
	for _, c := range s.cards {
		out = append(out, fmt.Sprintf("%s %s %d%%", sDim.Render("GPU"), progressBar(c.Use, 100, 5), c.Use),
			fmt.Sprintf("%s %.1f/%.1f GiB", sDim.Render("VRAM"), float64(c.Used)/1024, float64(c.Total)/1024))
	}
	if s.board.QueueAt.IsZero() {
		return out
	}
	var held []string
	running, waiting := s.counts()
	for _, j := range s.all {
		if j.State == slurm.Running && j.GPU != "" {
			held = append(held, j.ID)
		}
	}
	if len(held) > 0 {
		out = append(out, sDim.Render("held by ")+strings.Join(held, " "))
	} else if len(s.cards) > 0 {
		out = append(out, sDim.Render("held by no job"))
	}
	return append(out, sBlue.Render(fmt.Sprintf(icWorking+" %d running", running)), sRule.Render(fmt.Sprintf(icWaitBg+" %d waiting", waiting)))
}

// counts is how many jobs run and how many are pending for any reason.
func (s *jobStore) counts() (running, waiting int) {
	for _, j := range s.all {
		switch {
		case !j.End.IsZero():
		case j.State == slurm.Running:
			running++
		default:
			waiting++
		}
	}
	return running, waiting
}

func (v *jobsView) renderRow(a *App, r jobRow, sel bool, w int, now time.Time) string {
	marker := "  "
	switch {
	case sel:
		marker = sAccent.Render("▸ ")
	case r.issue != nil && a.marks[r.issue.ID]:
		marker = sOK.Render("+ ")
	}
	if r.job != nil {
		return marker + v.renderJob(a, r, sel, w-2, now)
	}
	if r.text == "" {
		return ""
	}
	right := r.right
	if right != "" {
		right = " " + right
	}
	text := ansi.Truncate(r.text, max(w-2-lipgloss.Width(right), 8), "…")
	if sel {
		text = sSel.Render(text)
	}
	gap := max(w-2-lipgloss.Width(text)-lipgloss.Width(right), 0)
	if r.key == "" && gap > 1 { // titles and lanes rule off their jobs
		return marker + text + " " + rule(gap-1) + right
	}
	return marker + text + strings.Repeat(" ", gap) + right
}

func (v *jobsView) renderJob(a *App, r jobRow, sel bool, w int, now time.Time) string {
	j := r.job
	st := jobStyle(j.State)
	if j.FailedAsExpected() {
		st = sDim
	}
	indent := "  " + strings.Repeat("  ", min(r.depth, jobIndentMax))
	if r.depth > 0 {
		indent = indent[:len(indent)-2] + sRule.Render("└ ")
	}
	left := indent + st.Render(jobGlyph[j.State]) + " " + sDim.Render(padRight(j.ID, v.idW)) + " "
	if j.Link.Source == slurm.Guessed {
		left += sDim.Render("~")
	}
	gpu := ""
	if w >= wideCols {
		gpu = " " + padRight(sDim.Render(j.GPU), 5)
	}
	right := " " + padLeft(sDim.Render(fmt.Sprintf("%dc", j.Cores)), 3) + gpu + " " + st.Render(padRight(j.Word, jobWordW)) + " " + padLeft(jobTime(j, now), jobTimeW)

	var note string
	switch {
	case r.strip > 0:
		note = j.Lane
		if r.strip > 1 {
			note += fmt.Sprintf(" ×%d", r.strip)
		}
		note += " " + age(j.End)
	case len(r.waits) > 0:
		refs := make([]string, len(r.waits))
		for i, id := range r.waits {
			refs[i] = jobRef(a, id)
		}
		note = "waits for " + strings.Join(refs, ", ")
	case j.FailedAsExpected():
		note = "expected " + age(j.End)
	case !j.State.Live():
		note = age(j.End)
	}
	room := max(w-lipgloss.Width(left)-lipgloss.Width(right), 8)
	name := jobName(j)
	if note != "" {
		// the note gives way first only where the name needs less than half the room
		note = " " + ansi.Truncate(note, max(room/2, room-lipgloss.Width(name)-1)-1, "…")
	}
	name = ansi.Truncate(name, max(room-lipgloss.Width(note), 1), "…")
	switch {
	case sel:
		name = sSel.Render(name)
	case j.State == slurm.Waiting:
		name = sDim.Render(name)
	}
	return left + padRight(name, room-lipgloss.Width(note)) + sDim.Render(note) + right
}

// pane shows the facts of the selected job beside a wide list.
func (v *jobsView) pane(a *App, w int, now time.Time) []string {
	j := v.current().job
	if j == nil {
		return nil
	}
	lines := []string{sSection.Render("Job "+j.ID) + " " + jobStyle(j.State).Render(j.Word)}
	fact := func(name, val string) {
		if val == "" {
			return
		}
		for i, l := range strings.Split(ansi.Wrap(val, max(w-9, 10), "/"), "\n") {
			if i > 0 {
				name = ""
			}
			lines = append(lines, padRight(sDim.Render(name), 9)+l)
		}
	}
	if j.Start.IsZero() && j.End.IsZero() {
		fact("reason", j.Reason)
	}
	fact("lane", j.Lane)
	bead := a.shortID(j.Link.Bead)
	if is := a.snap.Find(j.Link.Bead); is != nil {
		bead += " " + is.Title
	}
	switch {
	case j.Link.Source == slurm.Guessed:
		bead += " (guessed)"
	case bead == "" && j.Link.Session != "":
		bead = "unclear"
	}
	fact("bead", bead)
	if j.Link.Session != "" {
		_, label, _ := a.sessionBadge(j.Link.Session)
		fact("session", label)
	}
	fact("cores", fmt.Sprint(j.Cores))
	fact("gpu", j.GPU)
	if !j.Eligible.IsZero() {
		fact("queued", jobSpan(j.QueueTime(now)))
	}
	if !j.Start.IsZero() {
		fact("ran", jobSpan(j.RunTime(now)))
	}
	if j.Restarts > 0 {
		fact("requeued", fmt.Sprintf("%d×", j.Restarts))
	}
	if j.State == slurm.Failed {
		fact("exit", j.ExitCode)
	}
	fact("dir", j.WorkDir)
	fact("name", jobName(j))
	return lines
}
