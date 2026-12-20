package ui

import "strings"

var helpSections = []struct {
	title string
	keys  []string
}{
	{"Navigate", []string{"1-9 0 view", "b milestones", "0 live ledgers", "@ goals", "! jobs", "# topics", "+ log entry (Live)", "tab next view", "j/k move", "ctrl+d/u half page", "[/] prev/next group", "home/end top/bottom", "enter detail", "esc back", "/ search all", "r reload", "ctrl+o mouse on/off", "q quit"}},
	{"Act on selection", []string{"s status", "C claim", "c close", "n note", "p priority", "l label", "m machine", "x external ref", "e estimate", "d defer", "F link text claim", "P reparent", "a new child", "y yank id", "o open ref", "S bd sync"}},
	{"Reading (detail, Live ledger)", []string{"h/j/k/l move", "w/b/e words", "W/B/E WORDs", "0/^/$ line", "{/} paragraph", "gg/G top/bottom", "5G line 5", "H/M/L screen", "ctrl+d/u/f/b page", "zz/zt/zb center/top/bottom", "/ n N search", "i/t/= note/label/est"}},
	{"Views", []string{"f filter (Now, Backlog)", "M machine filter", "space mark (bulk actions)", "esc clear marks", "i inbox", "R resume agent", "/ or f filter, a remember, A for this machine, D forget (Memories)", "H show closed", "A aging days (Triage)", "Z fold text (detail)", "tab/S-tab next/prev link (detail)", "& link related bead (detail)", "enter open link, esc back", "h/l pane (Goals)", "x accept item (Goals)", "n create item bead (Goals)", "c next cycle (Goals)", "E edit goals.toml (Goals)", "enter output, unfold, or find a failed job (Jobs)", "w job it waits on (Jobs)", "B bead, R agent of the job (Jobs)", "X cancel job (Jobs)", "/ pick or type a topic; '<lane> lane' follows a lane (Topics)", "r read again (Topics)", "p repo, [/] other topic (Topics)", "+/- add or drop a bead (Topics)", "J go to job (Topics)", "s save, D forget topic (Topics)"}},
}

func (a *App) helpView(h int) string {
	legend := ""
	if _, ok := a.views[a.active].(*jobsView); ok {
		legend = " " + sSection.Render("Job symbols") + "\n\n " + strings.Join(flowChips(a.w-2, jobLegend()...), "\n ") + "\n\n"
	}
	var cols []string
	for _, s := range helpSections {
		var b strings.Builder
		b.WriteString(" " + sSection.Render(s.title) + "\n\n")
		for _, k := range s.keys {
			key, rest, _ := strings.Cut(k, " ")
			b.WriteString(" " + padRight(sKey.Render(key), 10) + rest + "\n")
		}
		cols = append(cols, b.String())
	}
	if a.w < 100 {
		return legend + strings.Join(cols, "\n")
	}
	return legend + joinCols(cols, a.w/len(cols))
}

func joinCols(cols []string, w int) string {
	split := make([][]string, len(cols))
	n := 0
	for i, c := range cols {
		split[i] = strings.Split(c, "\n")
		n = max(n, len(split[i]))
	}
	var b strings.Builder
	for r := 0; r < n; r++ {
		for i := range split {
			cell := ""
			if r < len(split[i]) {
				cell = split[i][r]
			}
			b.WriteString(padRight(cell, w))
		}
		b.WriteByte('\n')
	}
	return b.String()
}
