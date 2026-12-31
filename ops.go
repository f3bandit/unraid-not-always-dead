package main

// The individual operations behind each step.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const fioBin = "/usr/local/emhttp/plugins/notalwaysdead/bin/fio"

// A read slower than this is "slow": the drive had to retry. Wendell: a slow
// but successful read is a sector on its way out.
const slowReadMs = 1000

func signalNotifyImpl(c chan os.Signal, sigs ...os.Signal) { signal.Notify(c, sigs...) }

// longTest starts an extended self-test and follows it to the end. A test that
// was aborted or interrupted (spin-down, host reset) is started again, up to 3 tries.
// Returns whether it passed and the LBA of the first error, if one was logged.
func (r *runner) longTest(n int) (bool, *int64, error) {
	if r.step(n).Status != "running" {
		r.begin(n)
	}
	for try := 1; try <= 3; try++ {
		t, err := r.longTestOnce(n, try)
		if err != nil || t == nil || r.cancelled() {
			return false, nil, err
		}
		if t.Aborted {
			r.logf("   self-test %s, starting it again", strings.ToLower(t.Status))
			continue
		}
		s := r.step(n)
		if t.Passed {
			s.Detail = "passed: " + t.Status
		} else {
			s.Detail = "FAILED: " + t.Status
			if t.LBA != nil {
				s.Detail += fmt.Sprintf(" (first error at LBA %d)", *t.LBA)
			}
		}
		if n == 2 || n == 9 {
			r.finish(n, "done", s.Detail)
		} else {
			r.save()
		}
		return t.Passed, t.LBA, nil
	}
	r.finish(n, "failed", "the self-test was aborted 3 times")
	return false, nil, fmt.Errorf("extended self-test kept getting aborted (is something spinning the drive down or resetting it?)")
}

func (r *runner) longTestOnce(n, try int) (*SelfTest, error) {
	j := r.j
	dev := "/dev/" + j.Dev
	s := r.step(n)
	cur := smartSummaryOpt(dev, false)
	if !cur.OK {
		r.finish(n, "failed", cur.Error)
		return nil, fmt.Errorf("SMART unreadable: %s", cur.Error)
	}
	firstHours := -1
	if len(cur.LastTests) > 0 {
		firstHours = cur.LastTests[0].Hours
	}
	sawRunning := cur.TestRunning
	if !cur.TestRunning {
		out, err := r.run(time.Minute, "smartctl", "-t", "long", dev)
		if err != nil && !strings.Contains(out, "Testing has begun") {
			r.finish(n, "failed", "could not start the self-test")
			return nil, fmt.Errorf("smartctl -t long: %s", strings.TrimSpace(lastLine(out)))
		}
		sawRunning = true // started: the next time it isn't running, it has ended
	}
	est := cur.LongTestMin
	if est <= 0 {
		est = 900
	}
	deadline := time.Now().Add(time.Duration(est*3+120) * time.Minute)
	attempt := ""
	if try > 1 {
		attempt = fmt.Sprintf(" (attempt %d)", try)
	}
	s.Progress = 0
	s.Detail = fmt.Sprintf("started%s, drive estimates about %s", attempt, minutes(est))
	r.save()
	sleepCtx(r, 30*time.Second)
	for {
		if r.cancelled() {
			return nil, nil
		}
		cur = smartSummaryOpt(dev, false)
		if cur.OK {
			if cur.TestRunning {
				sawRunning = true
				s.Progress = float64(100 - cur.TestRemaining)
				s.Detail = fmt.Sprintf("%d%% remaining%s, drive estimate %s total", cur.TestRemaining, attempt, minutes(est))
				j.Current = cur
				r.save()
			} else if len(cur.LastTests) > 0 && (sawRunning || cur.LastTests[0].Hours != firstHours) {
				break
			}
		}
		if time.Now().After(deadline) {
			r.finish(n, "failed", "self-test never finished")
			return nil, fmt.Errorf("self-test did not finish in %s", minutes(est*3+120))
		}
		keepAwake(dev)
		sleepCtx(r, time.Minute)
	}
	j.Current = cur
	t := cur.LastTests[0]
	return &t, nil
}

// keepAwake does one small direct read so Unraid's spin-down timer sees activity.
// A spin-down (STANDBY) aborts a running extended self-test ("Aborted by host");
// ordinary reads don't, because smartctl runs the test in off-line (background) mode.
func keepAwake(dev string) {
	exec.Command("dd", "if="+dev, "of=/dev/null", "bs=4096", "count=1", "iflag=direct", "status=none").Run()
}

func sleepCtx(r *runner, d time.Duration) {
	select {
	case <-r.ctx.Done():
	case <-time.After(d):
	}
}

func minutes(m int) string {
	if m >= 120 {
		return fmt.Sprintf("%dh %02dm", m/60, m%60)
	}
	return fmt.Sprintf("%d min", m)
}

func lastLine(s string) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	return ls[len(ls)-1]
}

// kernelLogLBAs collects sectors named in I/O errors for this device from dmesg
// and the syslog. Kernel sector numbers are always 512-byte units.
func kernelLogLBAs(dev string, logical int) []int64 {
	text := ""
	if b, err := exec.Command("dmesg").Output(); err == nil {
		text += string(b)
	}
	for _, f := range []string{"/var/log/syslog.1", "/var/log/syslog"} {
		if b, err := os.ReadFile(f); err == nil {
			text += string(b)
		}
	}
	out := scanKernelText(text, dev, logical)
	if len(out) > 200 { // a drive throwing thousands of errors: test a sample, the fill step covers the rest
		out = out[:200]
	}
	return out
}

func scanKernelText(text, dev string, logical int) []int64 {
	re := regexp.MustCompile(`(?:I/O error|medium error|Unrecovered read error)[^\n]*dev ` + regexp.QuoteMeta(dev) + `,[^\n]*sector (\d+)`)
	seen := map[int64]bool{}
	var out []int64
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		v, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			continue
		}
		if logical == 4096 {
			v /= 8
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i] < out[k] })
	return out
}

// readSector reads one LBA with hdparm. Returns ok, slow or bad and the time taken.
func (r *runner) readSector(dev string, lba int64) (string, int64) {
	t0 := time.Now()
	out, err := r.run(2*time.Minute, "hdparm", "--read-sector", strconv.FormatInt(lba, 10), dev)
	ms := time.Since(t0).Milliseconds()
	failed := err != nil || strings.Contains(out, "FAILED") || strings.Contains(out, "bad/missing sense") || strings.Contains(out, "Input/output error")
	switch {
	case failed:
		r.logf("   LBA %d unreadable (%d ms)", lba, ms)
		return "bad", ms
	case ms >= slowReadMs:
		r.logf("   LBA %d read slowly (%d ms)", lba, ms)
		return "slow", ms
	}
	return "ok", ms
}

// physicalRange returns every logical LBA in the physical sector holding lba.
func (r *runner) physicalRange(lba int64) []int64 {
	per := int64(1)
	if b := r.j.Baseline; b != nil && b.LogicalBlock > 0 && b.PhysicalBlock > b.LogicalBlock {
		per = int64(b.PhysicalBlock / b.LogicalBlock)
	}
	start := lba - lba%per
	var out []int64
	for i := int64(0); i < per; i++ {
		out = append(out, start+i)
	}
	return out
}

// rewriteBad zeroes every suspect whose status is want (and slow ones), whole
// physical sector at a time, then reads each back.
func (r *runner) rewriteBad(n int, want string) error {
	if err := r.checkWritable(); err != nil {
		return err
	}
	dev := "/dev/" + r.j.Dev
	var todo []int
	for i, s := range r.j.Suspects {
		if s.Status == want || s.Status == "slow" {
			todo = append(todo, i)
		}
	}
	done := map[int64]bool{}
	fixed, still := 0, 0
	for k, i := range todo {
		if r.cancelled() {
			return nil
		}
		s := &r.j.Suspects[i]
		for _, l := range r.physicalRange(s.LBA) {
			if done[l] {
				continue
			}
			done[l] = true
			out, err := r.run(2*time.Minute, "hdparm", "--yes-i-know-what-i-am-doing", "--write-sector", strconv.FormatInt(l, 10), dev)
			if err != nil {
				r.logf("   write LBA %d failed: %s", l, strings.TrimSpace(lastLine(out)))
			}
		}
		st, ms := r.readSector(dev, s.LBA)
		s.ReadMs = ms
		if st == "ok" {
			s.Status = "fixed"
			fixed++
		} else {
			s.Status = "still-bad"
			still++
		}
		r.step(n).Progress = float64(k+1) * 100 / float64(len(todo))
		r.save()
	}
	r.finish(n, "done", fmt.Sprintf("rewrote %d sector(s): %d now read fine, %d still bad", len(todo), fixed, still))
	if n == 7 { // step 7 continues with a long test; keep it running
		s := r.step(n)
		s.Status, s.Ended = "running", ""
		r.save()
	}
	return nil
}

// probeNeighbors reads span LBAs either side of each center. Returns how many were bad.
func (r *runner) probeNeighbors(n int, dev string, centers []int64) int {
	span := int64(r.j.Span)
	if span <= 0 {
		span = 100
	}
	total := int64(len(centers)) * (2*span + 1)
	var probed int64
	bad := 0
	max := r.j.SizeBytes / 512
	if b := r.j.Baseline; b != nil && b.LogicalBlock == 4096 {
		max = r.j.SizeBytes / 4096
	}
	known := map[int64]bool{}
	for _, s := range r.j.Suspects {
		known[s.LBA] = true
	}
	for _, c := range centers {
		for l := c - span; l <= c+span; l++ {
			if r.cancelled() {
				return bad
			}
			probed++
			if l < 0 || l >= max || known[l] {
				continue
			}
			st, ms := r.readSector(dev, l)
			r.j.Probed++
			if st != "ok" {
				known[l] = true
				r.j.Suspects = append(r.j.Suspects, Suspect{LBA: l, Source: "neighbor", Status: st, ReadMs: ms})
				if st == "bad" {
					bad++
				}
			}
			if probed%10 == 0 {
				r.step(n).Progress = float64(probed) * 100 / float64(total)
				r.save()
			}
		}
	}
	return bad
}

func (r *runner) needFill(cur *SmartSummary) (bool, string) {
	j := r.j
	if j.Fill == "always" {
		return true, "full overwrite requested"
	}
	var why []string
	if cur.OK && cur.Attrs[197] > 0 {
		why = append(why, fmt.Sprintf("%d pending sector(s) remain", cur.Attrs[197]))
	}
	if n := r.count("", "still-bad"); n > 0 {
		why = append(why, fmt.Sprintf("%d sector(s) still unreadable after rewriting", n))
	}
	if j.Plan == "check" {
		if n := r.count("", "bad"); n > 1 {
			why = append(why, fmt.Sprintf("%d unreadable sectors", n))
		}
	}
	if cur.OK && len(cur.LastTests) > 0 && cur.LastTests[0].Failed() {
		why = append(why, "the last extended self-test failed")
	}
	if len(why) == 0 {
		return false, "no pending sectors and no unreadable sectors left"
	}
	return true, strings.Join(why, "; ")
}

// fill runs Wendell's fio command over the whole drive, tracking progress from
// the kernel's per-device write counter.
func (r *runner) fill(n int, dev string) error {
	if err := r.checkWritable(); err != nil {
		r.begin(n)
		r.finish(n, "failed", err.Error())
		return err
	}
	s := r.begin(n)
	stat := "/sys/block/" + r.j.Dev + "/stat"
	written := func() int64 {
		f := strings.Fields(readSys(stat))
		if len(f) < 7 {
			return 0
		}
		v, _ := strconv.ParseInt(f[6], 10, 64)
		return v * 512
	}
	start := written()
	args := []string{"--name=fill", "--filename=" + dev, "--rw=write", "--bs=8M", "--direct=1",
		"--iodepth=16", "--size=100%", "--verify=0", "--fill_device=1"}
	r.logf("$ fio %s", strings.Join(args, " "))
	cmd := exec.CommandContext(r.ctx, fioBin, args...)
	cmd.Stdout, cmd.Stderr = r.log, r.log
	if err := cmd.Start(); err != nil {
		r.finish(n, "failed", err.Error())
		return err
	}
	t0 := time.Now()
	doneCh := make(chan error, 1)
	go func() { doneCh <- cmd.Wait() }()
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case err := <-doneCh:
			if r.cancelled() {
				return nil
			}
			el := time.Since(t0)
			if err != nil {
				r.finish(n, "failed", "fio stopped with an error: "+err.Error())
				return fmt.Errorf("full overwrite failed: %v", err)
			}
			w := written() - start
			r.finish(n, "done", fmt.Sprintf("wrote %s in %s (%.0f MB/s)", humanSize(w), el.Round(time.Minute), float64(w)/1e6/el.Seconds()))
			return nil
		case <-tick.C:
			w := written() - start
			el := time.Since(t0).Seconds()
			pct := float64(w) * 100 / float64(r.j.SizeBytes)
			if pct > 100 {
				pct = 100
			}
			s.Progress = pct
			if w > 0 && el > 0 {
				rate := float64(w) / el
				left := time.Duration(float64(r.j.SizeBytes-w)/rate) * time.Second
				s.Detail = fmt.Sprintf("%s of %s, %.0f MB/s, about %s left", humanSize(w), humanSize(r.j.SizeBytes), rate/1e6, left.Round(time.Minute))
			}
			if c := smartSummaryOpt(dev, true); c.OK {
				r.j.Current = c
			}
			r.save()
		}
	}
}

func (r *runner) verdict() {
	j := r.j
	b, c := j.Baseline, j.Current
	var why []string
	bad := false
	warn := false
	if c == nil || !c.OK {
		j.Verdict, j.VerdictWhy = "Unknown", []string{"SMART could not be read at the end"}
		return
	}
	if c.Passed != nil && !*c.Passed {
		bad = true
		why = append(why, "the drive's own SMART health check reports FAILED")
	}
	if len(c.LastTests) > 0 && c.LastTests[0].Failed() {
		bad = true
		why = append(why, "the last extended self-test failed: "+c.LastTests[0].Status)
	}
	if c.Attrs[197] > 0 {
		bad = true
		why = append(why, fmt.Sprintf("%d pending sector(s) left", c.Attrs[197]))
	}
	if n := r.count("", "still-bad"); n > 0 {
		bad = true
		why = append(why, fmt.Sprintf("%d sector(s) could not be repaired", n))
	}
	if n := r.count("", "bad"); n > 0 {
		bad = true
		why = append(why, fmt.Sprintf("%d unreadable sector(s) found: unassign the drive and run Check and repair", n))
	}
	if n := r.count("", "slow") - r.count("neighbor", "slow"); n > 0 {
		warn = true
		why = append(why, fmt.Sprintf("%d sector(s) read slowly", n))
	}
	if b != nil {
		if d := c.Attrs[5] - b.Attrs[5]; d > 0 {
			warn = true
			why = append(why, fmt.Sprintf("reallocated sectors went from %d to %d during this job", b.Attrs[5], c.Attrs[5]))
		}
		if d := c.Attrs[187] - b.Attrs[187]; d > 0 {
			warn = true
			why = append(why, fmt.Sprintf("reported uncorrectable errors went from %d to %d", b.Attrs[187], c.Attrs[187]))
		}
	}
	if j.Previous != nil {
		if d := c.Attrs[5] - j.Previous[5]; d > 0 {
			warn = true
			why = append(why, fmt.Sprintf("reallocated sectors grew by %d since the last report (%s): keep watching it", d, j.PrevDate))
		}
	}
	if c.Attrs[5] > 0 && !warn {
		why = append(why, fmt.Sprintf("%d reallocated sector(s), stable during this job", c.Attrs[5]))
	}
	if r.count("neighbor", "slow") > 0 {
		warn = true
		why = append(why, fmt.Sprintf("%d neighboring sector(s) read slowly", r.count("neighbor", "slow")))
	}
	switch {
	case bad && j.Plan == "check":
		j.Verdict = "Problems found: see below"
	case bad:
		j.Verdict = "Replace: the drive could not be made healthy"
	case warn:
		j.Verdict = "Usable, but keep an eye on it: run another check in a few weeks"
	case j.Plan == "check":
		j.Verdict = "Healthy: no problems found"
	default:
		j.Verdict = "Healthy: repaired and passing"
	}
	if len(why) == 0 {
		why = []string{"self-test passed, no pending, reallocated or uncorrectable sectors"}
	}
	j.VerdictWhy = why
}

// ---- reports on the flash drive ----

type prevReport struct {
	final map[int]int64
	date  string
}

func saveReport(j *Job) {
	os.MkdirAll(reportDir, 0755)
	stamp := time.Now().Format("2006-01-02_1504")
	base := filepath.Join(reportDir, j.Serial+"_"+stamp)
	b, _ := json.MarshalIndent(j, "", " ")
	os.WriteFile(base+".json", b, 0644)
	if l, err := os.ReadFile(logPath(j.Serial)); err == nil {
		os.WriteFile(base+".log", l, 0644)
	}
}

func lastReportFor(serial string) *prevReport {
	files, _ := filepath.Glob(filepath.Join(reportDir, serial+"_*.json"))
	sort.Strings(files)
	for i := len(files) - 1; i >= 0; i-- {
		b, err := os.ReadFile(files[i])
		if err != nil {
			continue
		}
		var j Job
		if json.Unmarshal(b, &j) != nil || j.Current == nil || !j.Current.OK {
			continue
		}
		d := j.Ended
		if d == "" {
			d = j.Updated
		}
		return &prevReport{final: j.Current.Attrs, date: d}
	}
	return nil
}

type ReportInfo struct {
	File    string `json:"file"`
	Serial  string `json:"serial"`
	Model   string `json:"model"`
	Plan    string `json:"plan"`
	State   string `json:"state"`
	Verdict string `json:"verdict"`
	Ended   string `json:"ended"`
}

func listReports() []ReportInfo {
	files, _ := filepath.Glob(filepath.Join(reportDir, "*.json"))
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	var out []ReportInfo
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var j Job
		if json.Unmarshal(b, &j) != nil {
			continue
		}
		out = append(out, ReportInfo{File: filepath.Base(f), Serial: j.Serial, Model: j.Model, Plan: j.Plan,
			State: j.State, Verdict: j.Verdict, Ended: j.Ended})
	}
	return out
}

func tailFile(p string, n int) []string {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	var ls []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		ls = append(ls, sc.Text())
		if len(ls) > n*4 {
			ls = ls[len(ls)-n:]
		}
	}
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return ls
}
