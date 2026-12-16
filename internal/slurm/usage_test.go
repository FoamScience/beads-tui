package slurm

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestUsageJudge(t *testing.T) {
	const s = time.Second
	start := time.Unix(1000, 0)
	for _, c := range []struct {
		what  string
		cores int
		ran   time.Duration
		busy  float64 // average cores; below 0 for no CPU reading
		wait  float64 // share of the run time; below 0 for no pressure reading
		want  Verdict
	}{
		{"far more cores than kept busy", 6, 600 * s, 1.4, 0, Over},
		{"over, one second short of the minimum", 6, 59 * s, 1.4, 0, Fits},
		{"over, at the minimum", 6, 60 * s, 1.4, 0, Over},
		{"over without a pressure reading", 6, 600 * s, 1.4, -1, Over},
		{"exactly 1.5x", 6, 600 * s, 4, 0, Over},
		{"just below 1.5x", 6, 600 * s, 4.1, 0, Fits},
		{"1.5x, but no whole core to free", 2, 600 * s, 1.2, 0, Fits},
		{"idle on its only core", 1, 600 * s, 0, 0, Fits},
		{"idle on two cores", 2, 600 * s, 0, 0, Over},
		{"waits more than half the time", 2, 600 * s, 2, 0.51, Under},
		{"waits half the time", 2, 600 * s, 2, 0.5, Fits},
		{"under, one second short of the minimum", 2, 59 * s, 2, 0.9, Fits},
		{"under, at the minimum", 2, 60 * s, 2, 0.9, Under},
		{"waits on idle cores", 6, 600 * s, 1.4, 0.9, Under},
		{"waits, without a CPU reading", 2, 600 * s, -1, 0.9, Under},
		{"fully busy without a pressure reading", 2, 600 * s, 2, -1, Fits},
		{"no reading", 6, 600 * s, -1, -1, Fits},
	} {
		u := Usage{Start: start, At: start.Add(c.ran)}
		if c.busy >= 0 {
			u.HasCPU, u.CPU = true, time.Duration(c.busy*float64(c.ran))
		}
		if c.wait >= 0 {
			u.HasWait, u.Wait = true, time.Duration(c.wait*float64(c.ran))
		}
		if got := u.Judge(c.cores); got != c.want {
			t.Errorf("%s: verdict %v, want %v", c.what, got, c.want)
		}
	}
	u := Usage{Start: start, At: start.Add(600 * s), HasCPU: true, CPU: 840 * s}
	if got := u.Fit(); got != 2 {
		t.Errorf("suggested %d cores for 1.4 busy, want 2", got)
	}
}

func write(t *testing.T, path, s string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestUsageReadings(t *testing.T) {
	old := CgroupRoot
	defer func() { CgroupRoot = old }()
	CgroupRoot = t.TempDir()
	start := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	end := start.Add(5 * time.Minute)

	j := Job{ID: "7", Node: "host", State: Running, Cores: 2, Start: start}
	if _, ok := j.LiveUsage(); ok {
		t.Error("a job without a cgroup has a reading")
	}
	cg := filepath.Join(CgroupRoot, "system.slice", "host_slurmstepd.scope", "job_7")
	write(t, filepath.Join(cg, "cpu.stat"), "usage_usec 90000000\nuser_usec 80000000\n", end)
	write(t, filepath.Join(cg, "memory.current"), "1048576\n", end)
	write(t, filepath.Join(cg, "memory.peak"), "2097152\n", end)
	u, ok := j.LiveUsage()
	if !ok || !u.HasCPU || u.CPU != 90*time.Second || u.Mem != 1<<20 || u.Peak != 2<<20 || u.HasWait || !u.Start.Equal(start) {
		t.Errorf("live reading without pressure: %+v %v", u, ok)
	}
	write(t, filepath.Join(cg, "cpu.pressure"), "some avg10=4.56 avg60=4.97 avg300=5.32 total=52000000\nfull avg10=2.95 avg60=3.01 avg300=2.46 total=22346378\n", end)
	if u, _ = j.LiveUsage(); !u.HasWait || u.Wait != 52*time.Second {
		t.Errorf("live wait: %+v", u)
	}

	before := map[string]Usage{"7": {Start: start, At: time.Now().Add(-10 * time.Second), CPU: 75 * time.Second, HasCPU: true}}
	jobs := []Job{j}
	if ReadUsage("", jobs, before); !jobs[0].Usage.HasNow || jobs[0].Usage.Now < 1.4 || jobs[0].Usage.Now > 1.6 {
		t.Errorf("15 s of CPU time in 10 s: %+v", jobs[0].Usage)
	}
	jobs[0].Start = start.Add(time.Minute) // requeued, so its counters started over
	if ReadUsage("", jobs, before); jobs[0].Usage.HasNow {
		t.Errorf("load measured across a requeue: %+v", jobs[0].Usage)
	}
	jobs[0].Start, jobs[0].Node = start, "gone"
	if ReadUsage("", jobs, before); jobs[0].Usage.CPU != 75*time.Second {
		t.Errorf("the last reading is lost with the cgroup: %+v", jobs[0].Usage)
	}

	dir := t.TempDir()
	done := Job{ID: "8", State: Completed, Cores: 2, Submit: start, Start: start, End: end}
	if _, ok := done.EndUsage(dir); ok {
		t.Error("a job without files has a reading")
	}
	write(t, filepath.Join(dir, "8.cpu"), "60000000\n", end)
	write(t, filepath.Join(dir, "8.mem"), "4096\n", end)
	write(t, filepath.Join(dir, "8.psi"), "", end)
	u, ok = done.EndUsage(dir)
	if !ok || u.CPU != time.Minute || u.Peak != 4096 || u.HasWait || !u.At.Equal(end) {
		t.Errorf("finished without pressure: %+v %v", u, ok)
	}
	write(t, filepath.Join(dir, "8.psi"), "200000000\n", end)
	if u, _ = done.EndUsage(dir); u.Judge(2) != Under {
		t.Errorf("200 s of waiting in 300 s: %+v", u)
	}
	done.Restarts = 1
	for _, ext := range []string{".cpu", ".mem", ".psi"} {
		p := filepath.Join(dir, "8"+ext)
		if err := os.Chtimes(p, start.Add(-time.Hour), start.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if u, ok := done.EndUsage(dir); ok {
		t.Errorf("read the files of the run before the requeue: %+v", u)
	}

	write(t, filepath.Join(dir, "8.gpu"), "1797420945 11 2569\nbroken\n1797420950 34 1753\n17974", end)
	want := []GPUSample{{time.Unix(1797420945, 0), 11, 2569}, {time.Unix(1797420950, 0), 34, 1753}}
	if got := done.GPULog(dir); !reflect.DeepEqual(got, want) {
		t.Errorf("GPU log: %v", got)
	}
}

func TestUsageOutput(t *testing.T) {
	dir := t.TempDir()
	j := Job{ID: "9", Submit: time.Now().Add(-time.Minute)}
	if got := j.Output(dir, 100); got != (Tail{}) {
		t.Errorf("output of a job without a file: %+v", got)
	}
	p := filepath.Join(dir, "9.out")
	write(t, p, "\x1b[31mred\x1b[0m\r\n 10%\r 55%\r100%\r\na\tb\x07\x00\x1b]0;title\x07c\x1b[2J\x1b[H\nbad \xff ‮utf\n\n", time.Now())
	want := "red\n100%\na       bc\nbad � utf"
	if got := j.Output(dir, 1000); got.Text != want || got.Cut {
		t.Errorf("cleaned output %q, want %q", got.Text, want)
	}

	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	const size = 8 << 30 // sparse: reading it whole would not finish
	if _, err := f.WriteAt([]byte("half a line\nlast line\n"), size); err != nil {
		t.Skip("no sparse files here:", err)
	}
	f.Close()
	if got := j.Output(dir, 15); got.Text != "last line" || !got.Cut || got.Size != size+22 {
		t.Errorf("tail of a large file: %+v", got)
	}

	write(t, p, strings.Repeat(" 10%\r", 1000), time.Now())
	if got := j.Output(dir, 52); strings.TrimSpace(got.Text) != "10%" {
		t.Errorf("tail of one long progress line: %q", got.Text)
	}
	for _, end := range []string{"", "\n", "\r\n"} {
		write(t, p, "first\n"+strings.Repeat("x", 100)+end, time.Now())
		if got, want := j.Output(dir, 52), strings.Repeat("x", 52-len(end)); got.Text != want || !got.Cut {
			t.Errorf("last line longer than the limit, ending in %q: %+v", end, got)
		}
	}
}
