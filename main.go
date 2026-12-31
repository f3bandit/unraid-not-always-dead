// Not Always Dead: Wendell's (Level1Techs) "Mechanical Drive Bad Sectors: The
// Drive is Not Always Dead" procedure, packaged for Unraid.
// https://forum.level1techs.com/t/mechanical-drive-bad-sectors-the-drive-is-not-always-dead-a-primer/255113
//
// The web page talks to this binary through action.php:
//
//	notalwaysdead list                       drives + SMART + job summary (JSON)
//	notalwaysdead status <serial>            full job state + log tail (JSON)
//	notalwaysdead start <serial> <plan> <fill> <span> <typed-serial>
//	notalwaysdead stop <serial>
//	notalwaysdead clear <serial>             forget a finished job
//	notalwaysdead reports                    saved reports (JSON)
//	notalwaysdead run <serial>               the background job itself
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

var version = "dev"

func out(v any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(b)
	os.Stdout.Write([]byte("\n"))
}

func fail(msg string) {
	out(map[string]any{"ok": false, "error": msg})
	os.Exit(1)
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: notalwaysdead list|status|start|stop|clear|reports|version")
		os.Exit(2)
	}
	os.MkdirAll(stateDir, 0755)
	a := os.Args[2:]
	switch os.Args[1] {
	case "version":
		fmt.Println(version)
	case "list":
		out(map[string]any{"ok": true, "disks": listDisks(true)})
	case "status":
		need(a, 1)
		j, err := loadJob(a[0])
		if err != nil {
			out(map[string]any{"ok": true, "job": nil})
			return
		}
		out(map[string]any{"ok": true, "job": j, "log": tailFile(logPath(a[0]), 60)})
	case "start":
		need(a, 5)
		start(a[0], a[1], a[2], a[3], a[4])
	case "stop":
		need(a, 1)
		j, err := loadJob(a[0])
		if err != nil || j.State != "running" {
			fail("no job is running on this drive")
		}
		syscall.Kill(j.PID, syscall.SIGTERM)
		out(map[string]any{"ok": true})
	case "clear":
		need(a, 1)
		if j, err := loadJob(a[0]); err == nil && j.State == "running" {
			fail("the job is still running: stop it first")
		}
		for _, p := range []string{statePath(a[0]), logPath(a[0]), stateDir + "/" + a[0] + ".baseline.txt"} {
			os.Remove(p)
		}
		out(map[string]any{"ok": true})
	case "reports":
		out(map[string]any{"ok": true, "reports": listReports()})
	case "run":
		need(a, 1)
		runJob(a[0])
	default:
		fail("unknown command")
	}
}

func need(a []string, n int) {
	if len(a) < n {
		fail("missing arguments")
	}
}

func start(serial, plan, fillMode, spanS, typed string) {
	if plan != "check" && plan != "repair" && plan != "burnin" {
		fail("plan must be check, repair or burnin")
	}
	if fillMode != "auto" && fillMode != "always" && fillMode != "never" {
		fail("fill must be auto, always or never")
	}
	span, _ := strconv.Atoi(spanS)
	if span < 1 || span > 1000 {
		span = 100
	}
	d, err := findDisk(serial)
	if err != nil {
		fail(err.Error())
	}
	if j, err := loadJob(serial); err == nil && (j.State == "running" || j.State == "starting") {
		fail("a job is already running on this drive")
	}
	if plan == "burnin" {
		fillMode = "always"
	}
	if plan == "check" {
		fillMode = "never"
	} else {
		// every plan that writes needs a drive Unraid isn't using, and the serial typed in
		if !d.Writable {
			fail("this drive can only be checked: " + d.WhyNot)
		}
		if typed != d.Serial {
			fail("the serial you typed doesn't match this drive (" + d.Serial + ")")
		}
	}
	j := &Job{Serial: d.Serial, Dev: d.Dev, Model: d.Model, SizeBytes: d.SizeBytes, Plan: plan, Fill: fillMode,
		Span: span, State: "starting", Steps: stepTemplate(), Started: now(), Updated: now()}
	b, _ := json.MarshalIndent(j, "", " ")
	if err := os.WriteFile(statePath(serial), b, 0644); err != nil {
		fail(err.Error())
	}
	os.WriteFile(logPath(serial), []byte(fmt.Sprintf("%s Not Always Dead %s: %s plan on %s (%s, serial %s)\n",
		now(), version, plan, d.Path, d.Model, d.Serial)), 0644)
	self, _ := os.Executable()
	cmd := exec.Command(self, "run", serial)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if err := cmd.Start(); err != nil {
		fail(err.Error())
	}
	cmd.Process.Release()
	time.Sleep(300 * time.Millisecond)
	out(map[string]any{"ok": true})
}
