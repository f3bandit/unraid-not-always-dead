package main

import "testing"

func TestKernelRegex(t *testing.T) {
	// lines in the kernel's own formats (blk_print_req_error and sd's sense reporting)
	text := "[ 12.3] I/O error, dev sdc, sector 123456 op 0x0:(READ) flags 0x0 phys_seg 1 prio class 0\n" +
		"[ 12.4] critical medium error, dev sdc, sector 777 op 0x0:(READ) flags 0x80700 phys_seg 1 prio class 0\n" +
		"[ 12.5] I/O error, dev sdcd, sector 999 op 0x0:(READ)\n" +
		"[ 12.6] I/O error, dev sdd, sector 5 op 0x0:(READ)\n"
	got := scanKernelText(text, "sdc", 512)
	if len(got) != 2 || got[0] != 777 || got[1] != 123456 {
		t.Fatalf("got %v", got)
	}
	if g := scanKernelText(text, "sdc", 4096); g[1] != 123456/8 {
		t.Fatalf("4K: %v", g)
	}
}

func TestPhysicalRange(t *testing.T) {
	r := &runner{j: &Job{Baseline: &SmartSummary{LogicalBlock: 512, PhysicalBlock: 4096}}}
	g := r.physicalRange(1003)
	if len(g) != 8 || g[0] != 1000 || g[7] != 1007 {
		t.Fatalf("got %v", g)
	}
}
