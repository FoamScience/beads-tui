package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/FoamScience/beads-tui/internal/slurm"
	"github.com/charmbracelet/x/ansi"
)

const (
	paneTail  = 32 << 10  // bytes of output read for the pane
	pagerTail = 512 << 10 // and for the pager

	readGap     = time.Second // a job's files are not read again sooner
	paneOutputs = 3           // rows of output the pane keeps on a short terminal
)

// jobFiles is what the pane and the output pager show of one job's files.
type jobFiles struct {
	id    string
	limit int64 // how much of the output was asked for
	at    time.Time
	final bool // read after the job ended, so it will not change
	tail  slurm.Tail
	gpu   []slurm.GPUSample
	usage slurm.Usage // of a finished job, which may be older than the accounting window
}

// jobOutput is the pager over one job's output. It follows the output while the cursor rests on the
// last line and holds the text still otherwise.
type jobOutput struct {
	id    string // "" while closed
	tail  slurm.Tail
	read  bool
	drawn string // what the pager holds was wrapped for
	pg    pager
}

func (o *jobOutput) follows() bool { return o.pg.row >= len(o.pg.lines)-1 }

// take shows newly read output, unless the reader is further up.
func (o *jobOutput) take(f jobFiles) {
	if f.id != o.id || f.limit < pagerTail {
		return
	}
	if f.tail != o.tail && (!o.read || o.follows()) {
		o.tail, o.drawn = f.tail, ""
	}
	o.read = true
}

// covers tells whether a read of the job's files up to limit would be a repeat.
func (f jobFiles) covers(id string, limit int64, now time.Time) bool {
	return f.id == id && f.limit >= limit && (f.final || now.Sub(f.at) < readGap)
}

// readings is the latest usage of the running jobs.
func (s *jobStore) readings() map[string]slurm.Usage {
	out := map[string]slurm.Usage{}
	for _, j := range s.all {
		if j.State == slurm.Running && j.Usage.Known() {
			out[j.ID] = j.Usage
		}
	}
	return out
}

var verdictMark = map[slurm.Verdict]string{slurm.Over: "↓", slurm.Under: "↑"}

// coresCell is a job row's cores, as busy/requested where known, and an arrow towards a better request.
func coresCell(j *slurm.Job, wide bool) string {
	u, mark := j.Usage, " "
	if v := u.Judge(j.Cores); v != slurm.Fits {
		mark = sWarn.Render(verdictMark[v])
	}
	text := fmt.Sprintf("%dc", j.Cores)
	if !wide {
		return padLeft(sDim.Render(text)+mark, 4)
	}
	if u.HasCPU {
		text = fmt.Sprintf("%.1f/%s", u.Busy(), text)
	}
	return padLeft(sDim.Render(text)+mark, 9)
}

// laneCores is the cores a lane's running jobs hold and, when all of them are measured, keep busy now,
// or on average until a job's second reading.
func (s *jobStore) laneCores(lane string) string {
	held, busy, all := 0, 0.0, true
	for _, j := range s.all {
		if j.Lane != lane || j.State != slurm.Running {
			continue
		}
		held += j.Cores
		all = all && j.Usage.HasCPU
		if j.Usage.HasNow {
			busy += j.Usage.Now
		} else {
			busy += j.Usage.Busy()
		}
	}
	switch {
	case held == 0:
		return ""
	case !all:
		return sDim.Render(fmt.Sprintf("%dc held", held))
	}
	return sDim.Render(fmt.Sprintf("%.1f/%dc busy", busy, held))
}

// loadFiles reads the files of the job in the pager, or else in the pane, unless they were just read or
// are known to be final.
func (v *jobsView) loadFiles(a *App) tea.Cmd {
	id, limit := v.out.id, int64(pagerTail)
	if id == "" {
		if a.w < splitMinWidth || v.current().job == nil {
			return nil
		}
		id, limit = v.current().job.ID, paneTail
	}
	j, now := a.jobs.byID[id], time.Now()
	if j == nil || v.files.covers(id, limit, now) || v.asked.covers(id, limit, now) {
		return nil
	}
	v.asked = jobFiles{id: id, limit: limit, at: now}
	job := *j
	return func() tea.Msg {
		dir := slurm.FilesDir()
		m := jobFiles{id: id, limit: limit, at: time.Now(), final: !job.End.IsZero()}
		m.tail, m.gpu = job.Output(dir, limit), job.GPULog(dir)
		if m.final {
			m.usage, _ = job.EndUsage(dir)
		}
		return m
	}
}

// jobFiles refreshes the job files on screen.
func (a *App) jobFiles() tea.Cmd {
	if v, ok := a.views[a.active].(*jobsView); ok {
		return v.loadFiles(a)
	}
	return nil
}

func (v *jobsView) Msg(a *App, msg tea.Msg) tea.Cmd {
	m, ok := msg.(jobFiles)
	if !ok {
		return nil
	}
	if j := a.jobs.byID[m.id]; j != nil && !j.Usage.Known() {
		j.Usage = m.usage
	}
	if v.asked.id == m.id && v.asked.limit == m.limit {
		v.asked = jobFiles{}
	}
	if m.id == v.files.id && m.at.Before(v.files.at) {
		return nil
	}
	if o := &v.out; o.id != "" {
		if m.id != o.id || m.limit < pagerTail {
			return nil
		}
		v.files = m
		o.take(m)
		return nil
	}
	if r := v.current(); r.job != nil && r.job.ID == m.id {
		v.files = m
	}
	return nil
}

func (v *jobsView) openOutput(a *App, j *slurm.Job) tea.Cmd {
	if j.Start.IsZero() {
		return flash("job " + j.ID + " has not started, so it has no output")
	}
	v.out = jobOutput{id: j.ID}
	v.out.take(v.files)
	return v.loadFiles(a)
}

// outputKey handles a key while the pager is open; it reports whether the pager used it.
func (v *jobsView) outputKey(a *App, k string) (bool, tea.Cmd) {
	pg := &v.out.pg
	switch k {
	case "esc", "q":
		v.out = jobOutput{}
		return true, v.loadFiles(a)
	case "/":
		a.modal = newPrompt("Search in the output of job "+v.out.id, pg.search, func(q string) tea.Cmd {
			if q != "" && !pg.Search(q) {
				return flash("no match for " + q)
			}
			return nil
		})
		return true, nil
	}
	used := pg.Key(k)
	v.out.take(v.files)
	return used, nil
}

func (v *jobsView) renderOutput(a *App, w, h int, now time.Time) string {
	o := &v.out
	title := sSection.Render("Job " + o.id)
	var facts []string
	if j := a.jobs.byID[o.id]; j != nil {
		title += " " + jobStyle(j.State).Render(j.Word) + " " + jobTime(j, now) + "  " + jobName(j)
		usage := usageFacts(j)
		if v.files.id == j.ID {
			usage = append(usage, gpuFacts(j, v.files.gpu, 1)...)
		}
		for _, f := range usage {
			if f[0] != "" { // a graph
				facts = append(facts, sDim.Render(f[0])+" "+f[1])
			}
		}
	}
	lines := append([]string{title}, strings.Split(ansi.Wrap(strings.Join(facts, sDim.Render(" · ")), w, ""), "\n")...)
	var notes []string
	if o.tail.Cut {
		notes = append(notes, fmt.Sprintf("the last %s of %s", bytesText(pagerTail), bytesText(o.tail.Size)))
	}
	follows := o.follows()
	switch {
	case !o.read:
		notes = append(notes, "reading…")
	case v.files.final && v.files.tail == o.tail:
	case follows:
		notes = append(notes, "following")
	default:
		notes = append(notes, "held, G follows")
	}
	lines = append(lines, ruled("output", strings.Join(notes, ", "), w))
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], w, "…")
	}
	o.pg.SetSize(w, h-len(lines))
	o.pg.focused = true
	if key := fmt.Sprint(w); o.read && o.drawn != key {
		text := o.tail.Text
		if text == "" {
			text = sDim.Render("no output")
		}
		o.pg.SetContent(ansi.Hardwrap(text, w, true), false)
		if follows {
			o.pg.GotoLine(len(o.pg.lines) - 1)
		}
		o.drawn = key
	}
	return strings.Join(lines, "\n") + "\n" + o.pg.View()
}

func ruled(title, note string, w int) string {
	s := sSection.Render(title) + " "
	if note != "" {
		s += sDim.Render(note) + " "
	}
	return s + rule(w-lipgloss.Width(s))
}

func bytesText(n int64) string {
	for _, u := range []struct {
		size int64
		name string
	}{{1 << 30, "GiB"}, {1 << 20, "MiB"}, {1 << 10, "KiB"}} {
		switch f := float64(n) / float64(u.size); {
		case f >= 10:
			return fmt.Sprintf("%.0f %s", f, u.name)
		case f >= 1:
			return fmt.Sprintf("%.1f %s", f, u.name)
		}
	}
	return fmt.Sprintf("%d B", n)
}

// usageFacts is the CPU and memory lines of the pane, as name and value.
func usageFacts(j *slurm.Job) [][2]string {
	if j.Start.IsZero() {
		return nil
	}
	u, live := j.Usage, j.State == slurm.Running
	if !u.Known() {
		if live {
			return [][2]string{{"cpu", fmt.Sprintf("%d cores, usage not readable", j.Cores)}}
		}
		return [][2]string{{"cpu", fmt.Sprintf("%d cores, usage not recorded", j.Cores)}}
	}
	cpu := fmt.Sprintf("%d cores, use not recorded", j.Cores)
	if u.HasCPU {
		cpu = fmt.Sprintf("%.1f of %d cores on average", u.Busy(), j.Cores)
		if u.HasNow && live {
			cpu = fmt.Sprintf("%.1f cores now, ", u.Now) + cpu
		}
	}
	out := [][2]string{{"cpu", cpu}}
	wait := "not recorded, so too few cores would not show"
	if u.HasWait {
		wait = fmt.Sprintf("for a core %.0f%% of the time", 100*u.Waited())
	}
	out = append(out, [2]string{"waited", wait})
	switch u.Judge(j.Cores) {
	case slurm.Over:
		plural := "s"
		if u.Fit() == 1 {
			plural = ""
		}
		out = append(out, [2]string{"request", sWarn.Render(fmt.Sprintf("%s %d core%s would do", verdictMark[slurm.Over], u.Fit(), plural))})
	case slurm.Under:
		out = append(out, [2]string{"request", sWarn.Render(fmt.Sprintf("%s more than %d cores", verdictMark[slurm.Under], j.Cores))})
	default:
		if !u.Judged() {
			out = append(out, [2]string{"request", sDim.Render("judged after 1 min of running")})
		}
	}
	var mem []string
	if u.Mem > 0 && live {
		mem = append(mem, bytesText(u.Mem)+" now")
	}
	if u.Peak > 0 {
		mem = append(mem, "peak "+bytesText(u.Peak))
	}
	if len(mem) > 0 {
		out = append(out, [2]string{"memory", strings.Join(mem, ", ")})
	}
	return out
}

// gpuFacts draws the job's share of the GPU over its run, with averages so far.
func gpuFacts(j *slurm.Job, samples []slurm.GPUSample, w int) [][2]string {
	if j.GPU == "" || j.Start.IsZero() {
		return nil
	}
	held := map[string]string{"shard": "a share of the card", "card": "the whole card"}[j.GPU]
	if len(samples) == 0 {
		return [][2]string{{"gpu", held + ", no samples"}}
	}
	use, mem := make([]int, len(samples)), make([]int, len(samples))
	useSum, memSum, peak := 0, 0, 0
	for i, s := range samples {
		use[i], mem[i] = s.Use, s.Mem
		useSum, memSum, peak = useSum+s.Use, memSum+s.Mem, max(peak, s.Mem)
	}
	n, last := len(samples), samples[len(samples)-1]
	gib := func(mib int) string { return bytesText(int64(mib) << 20) }
	useNow, memNow := "", ""
	if j.State == slurm.Running {
		useNow, memNow = fmt.Sprintf("%d%% now, ", last.Use), gib(last.Mem)+" now, "
	}
	return [][2]string{
		{"gpu", fmt.Sprintf("%s%d%% on average, %s", useNow, useSum/n, held)},
		{"", sAccent.Render(sparkline(use, 100, w))},
		{"vram", fmt.Sprintf("%s%s on average, peak %s", memNow, gib(memSum/n), gib(peak))},
		{"", sAccent.Render(sparkline(mem, peak, w))},
	}
}

// sparkline draws values between 0 and top in at most w cells, each the mean of its stretch.
func sparkline(vals []int, top, w int) string {
	const bars = "▁▂▃▄▅▆▇█"
	levels := []rune(bars)
	n := min(len(vals), max(w, 1))
	var b strings.Builder
	for i := range n {
		from, to := i*len(vals)/n, (i+1)*len(vals)/n
		sum := 0
		for _, v := range vals[from:to] {
			sum += v
		}
		mean := float64(sum) / float64(to-from)
		b.WriteRune(levels[clamp(int(mean/float64(max(top, 1))*float64(len(levels))), 0, len(levels)-1)])
	}
	return b.String()
}

// paneLine is a line of the pane and how early it goes when the height is short.
type paneLine struct {
	text string
	drop int
}

const (
	dropNever = iota
	dropFact
	dropMinor
	dropBlank
	dropWrapped // the second and later lines of a fact
	dropGraph
	dropCommand // what a recorded command takes beyond the lines every command gets
)

// fitPane drops lines, the most dispensable first and from the bottom up, until h are left.
func fitPane(lines []paneLine, w, h int) []string {
	for drop := dropCommand; drop > dropNever; drop-- {
		for i := len(lines) - 1; i >= 0 && len(lines) > h; i-- {
			if lines[i].drop != drop {
				continue
			}
			if drop == dropWrapped || drop == dropCommand {
				lines[i-1].text = ansi.Truncate(lines[i-1].text+" …", w, "…")
			}
			lines = slices.Delete(lines, i, i+1)
		}
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.text
	}
	return out
}

// pane shows the selected job beside a wide list: its facts, what it uses and the end of its output.
func (v *jobsView) pane(a *App, w, h int, now time.Time) []string {
	j := v.current().job
	if j == nil {
		return nil
	}
	const nameW, commandLines, recordedLines = 9, 3, 10
	lines := []paneLine{{sSection.Render("Job "+j.ID) + " " + jobStyle(j.State).Render(j.Word), dropNever}}
	add := func(name, val string, drop int) {
		if val == "" {
			return
		}
		for i, l := range strings.Split(ansi.Wrap(val, max(w-nameW, 10), "/"), "\n") {
			if i > 0 {
				name, drop = "", dropWrapped
			}
			lines = append(lines, paneLine{padRight(sDim.Render(name), nameW) + l, drop})
		}
	}
	fact := func(name, val string) { add(name, val, dropFact) }
	minor := func(name, val string) { add(name, val, dropMinor) }
	if j.Start.IsZero() && j.End.IsZero() {
		fact("reason", j.Reason)
	}
	minor("lane", j.Lane)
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
	if j.Command == "" {
		fact("command", ansi.Truncate(jobName(j), commandLines*max(w-nameW, 10)-commandLines, "…"))
	} else {
		fact("name", jobName(j))
		from := len(lines)
		fact("command", ansi.Truncate(shortHomes(j.Command), recordedLines*max(w-nameW, 10), "…"))
		if len(lines) > from+recordedLines {
			lines = lines[:from+recordedLines]
			last := &lines[len(lines)-1]
			last.text = ansi.Truncate(last.text+" …", w, "…")
		}
		for i := from + commandLines; i < len(lines); i++ {
			lines[i].drop = dropCommand
		}
	}
	minor("dir", j.WorkDir)
	if j.Start.IsZero() {
		fact("cores", fmt.Sprint(j.Cores))
		fact("gpu", j.GPU)
	}
	if !j.Eligible.IsZero() {
		minor("queued", jobSpan(j.QueueTime(now)))
	}
	if !j.Start.IsZero() {
		fact("ran", jobSpan(j.RunTime(now)))
	}
	if j.Restarts > 0 {
		minor("requeued", fmt.Sprintf("%d×", j.Restarts))
	}
	if j.State == slurm.Failed {
		fact("exit", j.ExitCode)
	}
	if j.Start.IsZero() {
		return fitPane(lines, w, h)
	}
	lines = append(lines, paneLine{"", dropBlank})
	for _, f := range usageFacts(j) {
		fact(f[0], f[1])
	}
	var files jobFiles
	if v.files.id == j.ID {
		files = v.files
		for _, f := range gpuFacts(j, files.gpu, w-nameW) {
			drop := dropFact
			if f[0] == "" {
				drop = dropGraph
			}
			lines = append(lines, paneLine{padRight(sDim.Render(f[0]), nameW) + ansi.Truncate(f[1], w-nameW, "…"), drop})
		}
	}
	lines = append(lines, paneLine{"", dropBlank}, paneLine{ruled("output", "", w), dropNever})
	var out []string
	switch {
	case files.id == "":
		out = []string{sDim.Render("reading…")}
	case files.tail.Text == "":
		out = []string{sDim.Render("no output")}
	default:
		out = strings.Split(files.tail.Text, "\n")
	}
	shown := fitPane(lines, w, h-min(len(out), paneOutputs))
	for _, l := range out[max(len(out)-max(h-len(shown), 0), 0):] {
		shown = append(shown, ansi.Truncate(l, w, "…"))
	}
	return shown
}
