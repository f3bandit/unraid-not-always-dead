package main

// The job: Wendell's steps run one after another in a detached background process.
// State lives in /var/local/notalwaysdead/<serial>.json (read by the web page);
// finished jobs are copied to the flash drive as reports.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	stateDir  = "/var/local/notalwaysdead"
	reportDir = "/boot/config/plugins/notalwaysdead/reports"
)

type Step struct {
	N           int     `json:"n"`
	Key         string  `json:"key"`
	Name        string  `json:"name"`
	Desc        string  `json:"desc"`
	Destructive bool    `json:"destructive"`
	Status      string  `json:"status"` // pending running done skipped failed
	Detail      string  `json:"detail"`
	Progress    float64 `json:"progress"` // 0-100, -1 = no percentage
	Started     string  `json:"started,omitempty"`
	Ended       string  `json:"ended,omitempty"`
}

type Suspect struct {
	LBA    int64  `json:"lba"`
	Source string `json:"source"` // self-test, kernel log, neighbor
	Status string `json:"status"` // untested ok bad slow fixed still-bad
	ReadMs int64  `json:"read_ms"`
}

type Job struct {
	Serial     string        `json:"serial"`
	Dev        string        `json:"dev"`
	Model      string        `json:"model"`
	SizeBytes  int64         `json:"size_bytes"`
	Plan       string        `json:"plan"` // check repair burnin
	Fill       string        `json:"fill"` // auto always never
	Span       int           `json:"span"`
	State      string        `json:"state"` // running done failed stopped interrupted
	Step       int           `json:"step"`
	Steps      []Step        `json:"steps"`
	Suspects   []Suspect     `json:"suspects"`
	Probed     int           `json:"neighbors_probed"`
	Baseline   *SmartSummary `json:"baseline,omitempty"`
	Current    *SmartSummary `json:"current,omitempty"`
	Previous   map[int]int64 `json:"previous_report_attrs,omitempty"` // final attrs of the last report for this drive
	PrevDate   string        `json:"previous_report_date,omitempty"`
	Verdict    string        `json:"verdict"`
	VerdictWhy []string      `json:"verdict_why"`
	Started    string        `json:"started"`
	Updated    string        `json:"updated"`
	Ended      string        `json:"ended,omitempty"`
	PID        int           `json:"pid"`
	Error      string        `json:"error,omitempty"`
}

type JobBrief struct {
	State    string  `json:"state"`
	Plan     string  `json:"plan"`
	Step     int     `json:"step"`
	StepName string  `json:"step_name"`
	Progress float64 `json:"progress"`
	Verdict  string  `json:"verdict"`
}

func stepTemplate() []Step {
	return []Step{
		{N: 1, Key: "baseline", Status: "pending", Name: "Baseline SMART", Desc: "Read the drive's identity and full SMART data (smartctl -x) and keep it to compare against at the end."},
		{N: 2, Key: "longtest", Status: "pending", Name: "Extended self-test", Desc: "smartctl --test=long: the drive reads its whole surface. The self-test log gives the LBA of the first error, if any."},
		{N: 3, Key: "kernel", Status: "pending", Name: "Kernel log check", Desc: "Look in dmesg and the syslog for I/O errors on this drive that name specific sectors."},
		{N: 4, Key: "readtest", Status: "pending", Name: "Read-test suspect sectors", Desc: "hdparm --read-sector on every suspect LBA to confirm which ones are really bad."},
		{N: 5, Key: "rewrite", Status: "pending", Name: "Rewrite bad sectors", Desc: "hdparm --write-sector on each bad LBA (the whole physical sector) so the drive reallocates it, then read it back.", Destructive: true},
		{N: 6, Key: "neighbors", Status: "pending", Name: "Probe neighboring sectors", Desc: "Read the LBAs around every bad one. Neighbors are often bad too, and a read that stalls is a warning sign."},
		{N: 7, Key: "repairnb", Status: "pending", Name: "Repair neighbors, test again", Desc: "Rewrite the bad neighbors the same way, then run the extended self-test again.", Destructive: true},
		{N: 8, Key: "fill", Status: "pending", Name: "Full overwrite (fio)", Desc: "If errors persist or pending sectors remain: write the whole drive with fio (Wendell's command, 8M blocks, direct I/O).", Destructive: true},
		{N: 9, Key: "recheck", Status: "pending", Name: "Recheck and verdict", Desc: "Read SMART again (and run a final extended self-test after repairs) and compare reallocated, pending and uncorrectable counts with the baseline."},
	}
}

func now() string { return time.Now().Format("2006-01-02 15:04:05") }

func statePath(serial string) string { return filepath.Join(stateDir, serial+".json") }
func logPath(serial string) string   { return filepath.Join(stateDir, serial+".log") }

func loadJob(serial string) (*Job, error) {
	b, err := os.ReadFile(statePath(serial))
	if err != nil {
		return nil, err
	}
	var j Job
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, err
	}
	// a job whose process is gone without finishing was interrupted (reboot, kill)
	if j.State == "running" && !pidAlive(j.PID) {
		j.State = "interrupted"
	}
	if j.State == "starting" {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", j.Updated, time.Local); err == nil && time.Since(t) > time.Minute {
			j.State = "interrupted"
		}
	}
	return &j, nil
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	return err == nil && strings.Contains(string(b), "notalwaysdead")
}

func jobBrief(serial string) *JobBrief {
	j, err := loadJob(serial)
	if err != nil {
		return nil
	}
	b := &JobBrief{State: j.State, Plan: j.Plan, Step: j.Step, Verdict: j.Verdict}
	if j.Step >= 1 && j.Step <= len(j.Steps) {
		b.StepName = j.Steps[j.Step-1].Name
		b.Progress = j.Steps[j.Step-1].Progress
	}
	return b
}

// ---- the running job ----

type runner struct {
	mu  sync.Mutex
	j   *Job
	ctx context.Context
	log *os.File
}

func (r *runner) save() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.j.Updated = now()
	b, _ := json.MarshalIndent(r.j, "", " ")
	tmp := statePath(r.j.Serial) + ".tmp"
	if os.WriteFile(tmp, b, 0644) == nil {
		os.Rename(tmp, statePath(r.j.Serial))
	}
}

func (r *runner) logf(format string, a ...any) {
	fmt.Fprintf(r.log, "%s %s\n", now(), fmt.Sprintf(format, a...))
}

func (r *runner) step(n int) *Step { return &r.j.Steps[n-1] }

func (r *runner) begin(n int) *Step {
	s := r.step(n)
	r.j.Step = n
	s.Status, s.Started, s.Progress = "running", now(), -1
	r.logf("== Step %d: %s", n, s.Name)
	r.save()
	return s
}

func (r *runner) finish(n int, status, detail string) {
	s := r.step(n)
	s.Status, s.Detail, s.Ended = status, detail, now()
	if status == "done" {
		s.Progress = 100
	}
	r.logf("   step %d %s: %s", n, status, detail)
	r.save()
}

func (r *runner) skip(n int, why string) {
	s := r.step(n)
	s.Status, s.Detail = "skipped", why
	r.save()
}

func (r *runner) cancelled() bool { return r.ctx.Err() != nil }

// run executes a command, logging it and its output.
func (r *runner) run(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(r.ctx, timeout)
	defer cancel()
	r.logf("$ %s %s", name, strings.Join(args, " "))
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

// checkWritable re-reads the drive list right before a write and refuses if
// the drive moved, changed serial, or became assigned or mounted.
func (r *runner) checkWritable() error {
	d, err := findDisk(r.j.Serial)
	if err != nil {
		return err
	}
	if d.Dev != r.j.Dev {
		return fmt.Errorf("drive moved from %s to %s during the job", r.j.Dev, d.Dev)
	}
	if !d.Writable {
		return fmt.Errorf("writes not allowed: %s", d.WhyNot)
	}
	return nil
}

func runJob(serial string) {
	j, err := loadJob(serial)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	lf, _ := os.OpenFile(logPath(serial), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	r := &runner{j: j, ctx: ctx, log: lf}
	j.PID, j.State = os.Getpid(), "running"
	r.save()

	sig := make(chan os.Signal, 1)
	signalNotify(sig)
	go func() {
		<-sig
		r.logf("stop requested")
		cancel()
	}()

	err = r.steps()
	r.mu.Lock()
	switch {
	case r.cancelled():
		j.State = "stopped"
		exec.Command("smartctl", "-X", "/dev/"+j.Dev).Run() // abort a self-test left running
	case err != nil:
		j.State, j.Error = "failed", err.Error()
	default:
		j.State = "done"
	}
	if j.Step >= 1 && j.Steps[j.Step-1].Status == "running" {
		j.Steps[j.Step-1].Status = map[bool]string{true: "skipped", false: "failed"}[j.State == "stopped"]
		j.Steps[j.Step-1].Ended = now()
	}
	j.Ended = now()
	r.mu.Unlock()
	r.logf("job %s%s", j.State, map[bool]string{true: ": " + j.Error, false: ""}[j.Error != ""])
	r.save()
	saveReport(j)
}

func (r *runner) steps() error {
	j := r.j
	dev := "/dev/" + j.Dev
	repairing := j.Plan != "check"

	// 1. baseline
	r.begin(1)
	base := smartSummaryOpt(dev, false)
	if !base.OK {
		r.finish(1, "failed", base.Error)
		return fmt.Errorf("SMART unreadable: %s", base.Error)
	}
	if base.Serial != "" && base.Serial != j.Serial {
		r.finish(1, "failed", "serial mismatch")
		return fmt.Errorf("drive reports serial %s, expected %s", base.Serial, j.Serial)
	}
	j.Baseline, j.Current = base, base
	if base.Model != "" {
		j.Model = base.Model // sysfs cuts the model name short
	}
	if p := lastReportFor(j.Serial); p != nil {
		j.Previous, j.PrevDate = p.final, p.date
	}
	if out, _ := exec.Command("smartctl", "-x", dev).CombinedOutput(); len(out) > 0 {
		os.WriteFile(filepath.Join(stateDir, j.Serial+".baseline.txt"), out, 0644)
	}
	r.finish(1, "done", fmt.Sprintf("%s, %s, %d h powered on, %d°C; reallocated %d, pending %d, uncorrectable %d",
		base.Model, humanSize(base.CapacityBytes), base.PowerOnHours, base.TempC, base.Attrs[5], base.Attrs[197], base.Attrs[187]))
	if r.cancelled() {
		return nil
	}

	// 2. extended self-test
	_, lba, err := r.longTest(2)
	if err != nil || r.cancelled() {
		return err
	}
	if lba != nil {
		r.addSuspect(*lba, "self-test")
	}

	// 3. kernel log
	r.begin(3)
	found := kernelLogLBAs(j.Dev, base.LogicalBlock)
	for _, l := range found {
		r.addSuspect(l, "kernel log")
	}
	r.finish(3, "done", fmt.Sprintf("%d sector(s) named in I/O errors", len(found)))

	// 4. read-test suspects
	r.begin(4)
	bad := 0
	for i := range j.Suspects {
		if r.cancelled() {
			return nil
		}
		s := &j.Suspects[i]
		s.Status, s.ReadMs = r.readSector(dev, s.LBA)
		if s.Status == "bad" {
			bad++
		}
		r.step(4).Progress = float64(i+1) * 100 / float64(len(j.Suspects))
		r.save()
	}
	if len(j.Suspects) == 0 {
		r.finish(4, "done", "no suspect sectors to test")
	} else {
		r.finish(4, "done", fmt.Sprintf("%d of %d suspect sector(s) unreadable", bad, len(j.Suspects)))
	}

	weak := r.count("", "slow")

	// 5. rewrite bad sectors (and ones that only read slowly)
	if !repairing {
		r.skip(5, "read-only check")
	} else if bad == 0 && weak == 0 {
		r.skip(5, "no bad sectors to rewrite")
	} else {
		r.begin(5)
		if err := r.rewriteBad(5, "bad"); err != nil {
			r.finish(5, "failed", err.Error())
			return err
		}
	}
	if r.cancelled() {
		return nil
	}

	// 6. neighbors
	centers := []int64{}
	for _, s := range j.Suspects {
		if s.Status != "ok" && s.Status != "untested" {
			centers = append(centers, s.LBA)
		}
	}
	nbBad, nbFix := 0, 0
	if len(centers) == 0 {
		r.skip(6, "no bad sectors, so no neighbors to probe")
	} else {
		r.begin(6)
		nbBad = r.probeNeighbors(6, dev, centers)
		if r.cancelled() {
			return nil
		}
		nbFix = nbBad + r.count("neighbor", "slow")
		r.finish(6, "done", fmt.Sprintf("probed %d neighbor LBA(s): %d bad, %d slow", j.Probed, nbBad, r.count("neighbor", "slow")))
	}

	// 7. repair neighbors + long test again
	if !repairing {
		r.skip(7, "read-only check")
	} else if nbFix == 0 && bad == 0 && weak == 0 {
		r.skip(7, "nothing to repair")
	} else {
		r.begin(7)
		if nbFix > 0 {
			if err := r.rewriteBad(7, "bad"); err != nil {
				r.finish(7, "failed", err.Error())
				return err
			}
		}
		r.step(7).Detail = "running the extended self-test again"
		r.save()
		_, l2, err := r.longTest(7)
		if err != nil || r.cancelled() {
			return err
		}
		if l2 != nil {
			r.addSuspect(*l2, "self-test")
		}
		r.finish(7, "done", "self-test after repair: "+r.step(7).Detail)
	}

	// 8. full overwrite
	cur := smartSummaryOpt(dev, false)
	if cur.OK {
		j.Current = cur
	}
	need, why := r.needFill(cur)
	switch {
	case !repairing:
		r.skip(8, "read-only check"+map[bool]string{true: " (a repair would overwrite: " + why + ")", false: ""}[need])
	case j.Fill == "never":
		r.skip(8, "full overwrite turned off for this job")
	case j.Fill == "auto" && !need:
		r.skip(8, "not needed: "+why)
	default:
		if err := r.fill(8, dev); err != nil {
			return err
		}
		if r.cancelled() {
			return nil
		}
	}

	// 9. recheck + verdict
	r.begin(9)
	if repairing && (r.step(5).Status == "done" || r.step(7).Status == "done" || r.step(8).Status == "done") {
		r.step(9).Detail = "final extended self-test"
		r.save()
		if _, _, err := r.longTest(9); err != nil || r.cancelled() {
			return err
		}
		r.step(9).Status = "running"
	}
	if cur := smartSummaryOpt(dev, false); cur.OK {
		j.Current = cur
	}
	r.verdict()
	r.finish(9, "done", j.Verdict)
	return nil
}

func (r *runner) count(source, status string) int {
	n := 0
	for _, s := range r.j.Suspects {
		if (source == "" || s.Source == source) && s.Status == status {
			n++
		}
	}
	return n
}

func (r *runner) addSuspect(lba int64, source string) {
	if lba < 0 {
		return
	}
	for _, s := range r.j.Suspects {
		if s.LBA == lba {
			return
		}
	}
	r.j.Suspects = append(r.j.Suspects, Suspect{LBA: lba, Source: source, Status: "untested"})
	r.logf("   suspect LBA %d (%s)", lba, source)
}

func humanSize(b int64) string {
	switch {
	case b >= 1e12:
		return fmt.Sprintf("%.1f TB", float64(b)/1e12)
	case b >= 1e9:
		return fmt.Sprintf("%.0f GB", float64(b)/1e9)
	}
	return fmt.Sprintf("%d MB", b/1e6)
}

var signalNotify = func(c chan os.Signal) {
	signalNotifyImpl(c, syscall.SIGTERM, syscall.SIGINT)
}
