package ui

import (
	"fmt"

	"github.com/FoamScience/beads-tui/internal/slurm"
)

// Nerd Font glyphs of the Slurm jobs.
const (
	icCores    = "\uf2db"     // microchip
	icGPU      = "\U000f08ae" // expansion card
	icMemory   = "\U000f035b" // memory chip
	icShare    = "\uf200"     // pie chart
	icWhole    = "\uf111"     // circle
	icExpected = "\uf0c3"     // flask
	icUnlinked = "\uf127"     // broken link
	icSession  = "\uf086"     // comments
	icOutput   = "\uf120"     // terminal
	icDir      = "\uf07b"     // folder
	icName     = "\uf02b"     // tag
	icReason   = "\uf05a"     // info
	icHeld     = "\uf023"     // lock
	icNever    = "\uf05e"     // ban
	icTimeout  = "\uf253"     // hourglass, run out
	icDeadline = "\uf273"     // crossed calendar
	icNode     = "\uf233"     // server
	icPaused   = "\uf04c"     // pause
	icRan      = "\uf017"     // clock
)

var jobGlyph = map[slurm.State]string{
	slurm.Running: icWorking, slurm.Pending: icWaitBg, slurm.Waiting: "⋯", slurm.Requeued: "↻", slurm.Ended: "·",
	slurm.Completed: "✓", slurm.Failed: "✗", slurm.Cancelled: "⊘",
}

// wordGlyph is for the states that say more than their kind.
var wordGlyph = map[string]string{
	"held": icHeld, "never runs": icNever, "suspended": icPaused, "stopped": icPaused,
	"timeout": icTimeout, "deadline": icDeadline, "out of mem": icMemory, "node fail": icNode, "boot fail": icNode,
}

var gpuGlyph = map[string]string{"shard": icShare, "card": icWhole}

// jobIcon is the job's state as one coloured glyph.
func jobIcon(j *slurm.Job) string {
	if j.FailedAsExpected() {
		return sDim.Render(icExpected)
	}
	g := wordGlyph[j.Word]
	if g == "" {
		g = jobGlyph[j.State]
	}
	return jobStyle(j.State).Render(g)
}

func stateCount(s slurm.State, n int) string {
	return jobStyle(s).Render(fmt.Sprintf("%s %d", jobGlyph[s], n))
}

// jobLegend explains the symbols of the Jobs tab.
func jobLegend() []string {
	var out []string
	for _, s := range []struct {
		st   slurm.State
		word string
	}{{slurm.Running, "running"}, {slurm.Pending, "pending"}, {slurm.Waiting, "waits for a job"}, {slurm.Requeued, "requeued"},
		{slurm.Ended, "ended, result not in yet"}, {slurm.Completed, "completed"}, {slurm.Failed, "failed"}, {slurm.Cancelled, "cancelled"}} {
		out = append(out, jobStyle(s.st).Render(jobGlyph[s.st])+" "+s.word)
	}
	for _, s := range [][2]string{
		{icExpected, "failed as expected"}, {icTimeout, "timeout"}, {icDeadline, "deadline"}, {icNode, "node failed"}, {icHeld, "held"},
		{icNever, "never runs"}, {icPaused, "suspended"}, {icCores, "cores: busy/requested"}, {icMemory, "memory, or ran out of it"}, {icGPU, "GPU"},
		{icShare, "share of the GPU"}, {icWhole, "whole GPU"}, {"↓", "fewer cores would do"}, {"↑", "needs more cores"},
		{"ø", "average"}, {"▲", "peak"}, {icCores + " " + icWaitBg, "time short of a core"}, {icRan, "run time"}, {"←", "waits for, held by"}, {"~", "bead guessed"},
		{icUnlinked, "no bead"}, {icSession, "session"}, {icBeads, "bead"}, {icLane, "lane"}, {icName, "name"}, {"$", "command"}, {icDir, "directory"},
		{icReason, "reason"}, {icOutput, "output"}, {"∅", "none"}, {"?", "not known"},
	} {
		out = append(out, sAccent.Render(s[0])+" "+s[1])
	}
	return out
}
