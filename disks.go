package main

// Drive discovery: every whole disk the kernel sees, with how Unraid is using it.

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type Disk struct {
	Dev        string        `json:"dev"`  // sdb
	Path       string        `json:"path"` // /dev/sdb
	Model      string        `json:"model"`
	Serial     string        `json:"serial"`
	SizeBytes  int64         `json:"size_bytes"`
	Rotational bool          `json:"rotational"`
	Transport  string        `json:"transport"`  // sata, usb, nvme
	Assignment string        `json:"assignment"` // disk1, parity, cache, flash ... or "" when unassigned
	Mounted    []string      `json:"mounted"`    // mount points of the disk or its partitions
	Holders    []string      `json:"holders"`    // md/dm devices built on it
	Writable   bool          `json:"writable"`   // the write steps may run on it
	WhyNot     string        `json:"why_not"`    // reason when not writable
	Smart      *SmartSummary `json:"smart,omitempty"`
	Job        *JobBrief     `json:"job,omitempty"`
}

func readSys(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// unraidAssignments maps a disk id (model_serial) or serial to its Unraid slot name,
// from /var/local/emhttp/disks.ini (array, parity, pools, flash, boot).
func unraidAssignments() map[string]string {
	out := map[string]string{}
	f, err := os.Open("/var/local/emhttp/disks.ini")
	if err != nil {
		return out
	}
	defer f.Close()
	var slot, id, device string
	flush := func() {
		if slot != "" && (id != "" || device != "") {
			if id != "" {
				out["id:"+id] = slot
			}
			if device != "" {
				out["dev:"+device] = slot
			}
		}
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(l, "[") {
			flush()
			slot, id, device = strings.Trim(l, `[]"`), "", ""
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"`)
		switch k {
		case "id":
			id = v
		case "device":
			device = v
		}
	}
	flush()
	return out
}

// mounts returns mount points keyed by block device name (sdb1 -> /mnt/disks/x).
func mounts() map[string][]string {
	out := map[string][]string{}
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 2 || !strings.HasPrefix(fs[0], "/dev/") {
			continue
		}
		dev := filepath.Base(fs[0])
		if r, err := filepath.EvalSymlinks(fs[0]); err == nil {
			dev = filepath.Base(r)
		}
		out[dev] = append(out[dev], fs[1])
	}
	// swap partitions are in use too, though they don't appear in /proc/mounts
	if b, err := os.ReadFile("/proc/swaps"); err == nil {
		for _, l := range strings.Split(string(b), "\n")[1:] {
			fs := strings.Fields(l)
			if len(fs) > 0 && strings.HasPrefix(fs[0], "/dev/") {
				dev := filepath.Base(fs[0])
				if r, err := filepath.EvalSymlinks(fs[0]); err == nil {
					dev = filepath.Base(r)
				}
				out[dev] = append(out[dev], "swap")
			}
		}
	}
	return out
}

func listDisks(withSmart bool) []Disk {
	assign := unraidAssignments()
	mnt := mounts()
	ents, _ := os.ReadDir("/sys/block")
	var disks []Disk
	for _, e := range ents {
		name := e.Name()
		if !(strings.HasPrefix(name, "sd") || strings.HasPrefix(name, "nvme")) {
			continue
		}
		sys := "/sys/block/" + name
		sectors, _ := strconv.ParseInt(readSys(sys+"/size"), 10, 64)
		if sectors == 0 {
			continue
		}
		d := Disk{Dev: name, Path: "/dev/" + name, SizeBytes: sectors * 512,
			Rotational: readSys(sys+"/queue/rotational") == "1"}
		d.Model = readSys(sys + "/device/model")
		if strings.HasPrefix(name, "nvme") {
			d.Transport = "nvme"
			d.Serial = readSys(sys + "/device/serial")
		} else {
			d.Transport = "sata"
			if l, err := os.Readlink(sys); err == nil && strings.Contains(l, "/usb") {
				d.Transport = "usb"
			}
		}
		// serial from /dev/disk/by-id (ata-MODEL_SERIAL / usb-..._SERIAL)
		if d.Serial == "" {
			d.Serial = serialFromByID(name)
		}
		d.Model = strings.TrimSpace(d.Model)
		// mounts of the disk itself and its partitions
		d.Mounted = append(d.Mounted, mnt[name]...)
		parts, _ := filepath.Glob(sys + "/" + name + "*")
		for _, p := range parts {
			pn := filepath.Base(p)
			d.Mounted = append(d.Mounted, mnt[pn]...)
			hs, _ := os.ReadDir(p + "/holders")
			for _, h := range hs {
				d.Holders = append(d.Holders, h.Name())
			}
		}
		hs, _ := os.ReadDir(sys + "/holders")
		for _, h := range hs {
			d.Holders = append(d.Holders, h.Name())
		}
		// Unraid slot: by device name, or by the ata id Unraid stores (MODEL_SERIAL)
		d.Assignment = assign["dev:"+name]
		if d.Assignment == "" && d.Serial != "" {
			for k, v := range assign {
				if strings.HasPrefix(k, "id:") && strings.HasSuffix(k, "_"+d.Serial) {
					d.Assignment = v
				}
			}
		}
		d.Writable, d.WhyNot = writeAllowed(d)
		if withSmart {
			d.Smart = smartSummaryOpt(d.Path, true)
			if d.Smart.OK && d.Smart.Model != "" {
				d.Model = d.Smart.Model // sysfs cuts the model name short
			}
		}
		if d.Serial != "" {
			d.Job = jobBrief(d.Serial)
		}
		disks = append(disks, d)
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].Dev < disks[j].Dev })
	return disks
}

func serialFromByID(dev string) string {
	ents, _ := os.ReadDir("/dev/disk/by-id")
	for _, e := range ents {
		n := e.Name()
		if !(strings.HasPrefix(n, "ata-") || strings.HasPrefix(n, "usb-")) || strings.Contains(n, "-part") {
			continue
		}
		t, err := filepath.EvalSymlinks("/dev/disk/by-id/" + n)
		if err != nil || filepath.Base(t) != dev {
			continue
		}
		if strings.HasPrefix(n, "ata-") {
			i := strings.LastIndex(n, "_")
			if i > 0 {
				return n[i+1:]
			}
		}
	}
	return ""
}

// writeAllowed decides whether the destructive steps may touch this disk.
func writeAllowed(d Disk) (bool, string) {
	switch {
	case d.Serial == "":
		return false, "no serial number: the drive can't be identified safely"
	case d.Assignment != "":
		return false, fmt.Sprintf("assigned in Unraid as %s: unassign it first", d.Assignment)
	case len(d.Mounted) > 0:
		return false, "mounted at " + strings.Join(d.Mounted, ", ") + ": unmount it first"
	case len(d.Holders) > 0:
		return false, "in use by " + strings.Join(d.Holders, ", ")
	case d.Transport == "usb":
		return false, "connected over USB: many USB bridges don't pass sector commands through; put it in a drive bay"
	case d.Transport == "nvme" || !d.Rotational:
		return false, "not a spinning hard drive: Wendell's guide is for mechanical drives"
	}
	return true, ""
}

func findDisk(serial string) (Disk, error) {
	for _, d := range listDisks(false) {
		if d.Serial == serial {
			return d, nil
		}
	}
	return Disk{}, fmt.Errorf("no drive with serial %s is connected", serial)
}
