package slurm

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// CgroupRoot is where the cgroup v2 tree is mounted.
var CgroupRoot = "/sys/fs/cgroup"

const (
	judgedAfter = time.Minute
	overRatio   = 1.5              // requested cores over busy ones
	fitMargin   = 1.25             // headroom of a suggested request, as tspn sizes one from past runs
	nowWithin   = 15 * time.Second // readings further apart say nothing about the load right now
	waitShare   = 0.5              // share of the run time some task waited for a core; a first guess to tune
)

// Verdict is how a job's requested cores compare with what it used.
type Verdict int

const (
	Fits Verdict = iota // or too little known to tell
	Over
	Under
)

// Usage is what one run of a job used from Start to At. What was not recorded is false, or 0 for memory.
type Usage struct {
	Start, At       time.Time
	CPU             time.Duration
	Wait            time.Duration // how long some task waited for a core
	HasCPU, HasWait bool
	Mem, Peak       int64   // bytes; Mem only while it runs
	Now             float64 // cores kept busy since the reading before
	HasNow          bool
}

// Known tells whether anything was recorded.
func (u Usage) Known() bool { return u.HasCPU || u.HasWait || u.Peak > 0 }

func (u Usage) Ran() time.Duration { return max(u.At.Sub(u.Start), 0) }

// Busy is how many cores the run kept busy on average.
func (u Usage) Busy() float64 { return share(u.CPU, u.Ran()) }

// Waited is the share of the run time some task waited for a core.
func (u Usage) Waited() float64 { return share(u.Wait, u.Ran()) }

func share(d, of time.Duration) float64 {
	if of <= 0 {
		return 0
	}
	return float64(d) / float64(of)
}

// Judged tells whether the run is long enough for a verdict.
func (u Usage) Judged() bool { return u.Ran() >= judgedAfter }

// Fit is the number of cores to request for a run like this one.
func (u Usage) Fit() int { return max(int(math.Ceil(u.Busy()*fitMargin)), 1) }

// Judge compares the cores a job requested with what it used. Waiting for cores wins over idle ones:
// such a job must not be told to ask for fewer.
func (u Usage) Judge(cores int) Verdict {
	switch {
	case !u.Judged():
		return Fits
	case u.HasWait && u.Waited() > waitShare:
		return Under
	case u.HasCPU && float64(cores) >= overRatio*u.Busy() && u.Fit() < cores:
		return Over
	}
	return Fits
}

// LiveUsage reads the counters of a job running on this machine; false when it has no cgroup here.
func (j *Job) LiveUsage() (Usage, bool) {
	u := Usage{Start: j.Start, At: time.Now()}
	if j.Start.IsZero() || j.Node == "" {
		return u, false
	}
	dir := filepath.Join(CgroupRoot, "system.slice", j.Node+"_slurmstepd.scope", "job_"+j.ID)
	stat, err := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return u, false
	}
	var usec int64
	for line := range strings.Lines(string(stat)) {
		if n, _ := fmt.Sscanf(line, "usage_usec %d", &usec); n == 1 {
			u.CPU, u.HasCPU = time.Duration(usec)*time.Microsecond, true
			break
		}
	}
	pressure, _ := os.ReadFile(filepath.Join(dir, "cpu.pressure"))
	some, _, _ := strings.Cut(string(pressure), "\n")
	if _, total, ok := strings.Cut(some, "total="); ok && strings.HasPrefix(some, "some ") {
		u.Wait, u.HasWait = parseUsec(total)
	}
	u.Mem, _ = readCount(filepath.Join(dir, "memory.current"))
	u.Peak, _ = readCount(filepath.Join(dir, "memory.peak"))
	return u, true
}

// EndUsage reads what tspn recorded in dir when the job ended; false when it recorded nothing.
func (j *Job) EndUsage(dir string) (Usage, bool) {
	u := Usage{Start: j.Start, At: j.End}
	if b, err := os.ReadFile(j.runFile(dir, ".cpu")); err == nil {
		u.CPU, u.HasCPU = parseUsec(string(b))
	}
	if b, err := os.ReadFile(j.runFile(dir, ".psi")); err == nil {
		u.Wait, u.HasWait = parseUsec(string(b))
	}
	u.Peak, _ = readCount(j.runFile(dir, ".mem"))
	return u, u.Known()
}

// ReadUsage fills in what every running or finished job used. A running job without a reading keeps
// the one before of the same run.
func ReadUsage(dir string, jobs []Job, before map[string]Usage) {
	for i := range jobs {
		j := &jobs[i]
		switch {
		case j.Start.IsZero():
		case !j.End.IsZero():
			j.Usage, _ = j.EndUsage(dir)
		default:
			old := before[j.ID]
			if !old.Start.Equal(j.Start) {
				old = Usage{}
			}
			u, ok := j.LiveUsage()
			if !ok {
				u = old
				u.HasNow = false
			} else if dt := u.At.Sub(old.At); old.HasCPU && u.HasCPU && dt > 0 && dt <= nowWithin {
				u.Now, u.HasNow = share(u.CPU-old.CPU, dt), true
			}
			j.Usage = u
		}
	}
}

// runFile is File without what an earlier run of a requeued job left.
func (j *Job) runFile(dir, ext string) string {
	p := j.File(dir, ext)
	if p == "" {
		return ""
	}
	if st, err := os.Stat(p); err != nil || st.ModTime().Before(j.Start) {
		return ""
	}
	return p
}

func parseUsec(s string) (time.Duration, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return time.Duration(n) * time.Microsecond, err == nil
}

func readCount(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}

// GPUSample is the load of a job's own processes on the GPU at one moment.
type GPUSample struct {
	At  time.Time
	Use int // %
	Mem int // MiB
}

// GPULog reads the samples tspn takes of a GPU job's current or last run.
func (j *Job) GPULog(dir string) []GPUSample {
	b, err := os.ReadFile(j.runFile(dir, ".gpu"))
	if err != nil {
		return nil
	}
	var out []GPUSample
	for line := range strings.Lines(string(b)) {
		var at int64
		var s GPUSample
		// a line without its end is still being written
		if n, _ := fmt.Sscanf(line, "%d %d %d\n", &at, &s.Use, &s.Mem); n == 3 && strings.HasSuffix(line, "\n") {
			s.At = time.Unix(at, 0)
			out = append(out, s)
		}
	}
	return out
}

// Tail is the end of a job's output, safe to draw.
type Tail struct {
	Text string
	Size int64 // of the whole file
	Cut  bool  // whether the file holds more before Text
}

// Output reads the last limit bytes of the job's output file; empty when it has written none.
func (j *Job) Output(dir string, limit int64) Tail {
	f, err := os.Open(j.File(dir, ".out"))
	if err != nil {
		return Tail{}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Tail{}
	}
	from := max(st.Size()-limit, 0)
	b, err := io.ReadAll(io.NewSectionReader(f, from, limit))
	if err != nil {
		return Tail{}
	}
	s := string(b)
	if from > 0 { // starts inside a line, which stays when nothing follows it
		if rest := s[strings.IndexAny(s, "\r\n")+1:]; strings.TrimSpace(rest) != "" {
			s = rest
		}
	}
	return Tail{Text: clean(s), Size: st.Size(), Cut: from > 0}
}

// clean keeps the last state of every progress line and drops escape sequences and control characters.
func clean(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		states := strings.FieldsFunc(l, func(r rune) bool { return r == '\r' })
		last := ""
		for k := len(states) - 1; k >= 0 && last == ""; k-- {
			if strings.TrimSpace(states[k]) != "" {
				last = states[k]
			}
		}
		lines[i] = cleanLine(cmp.Or(last, strings.Trim(l, "\r")))
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

func cleanLine(s string) string {
	const tab = 8
	var b strings.Builder
	col := 0
	for _, r := range ansi.Strip(strings.ToValidUTF8(s, "�")) {
		switch {
		case r == '\t':
			n := tab - col%tab
			b.WriteString(strings.Repeat(" ", n))
			col += n
		case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp): // Cf holds the text direction overrides
		default:
			b.WriteRune(r)
			col++
		}
	}
	return b.String()
}
