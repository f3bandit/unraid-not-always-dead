package main

// SMART through smartctl's JSON output (smartctl 7.x ships with Unraid).

import (
	"encoding/json"
	"os/exec"
	"strings"
)

// Attributes Wendell watches, plus 198 (offline uncorrectable) and temperature.
var watchedAttrs = []int{5, 187, 197, 198, 194}

var attrNames = map[int]string{
	5:   "Reallocated sectors",
	187: "Reported uncorrectable",
	197: "Pending sectors",
	198: "Offline uncorrectable",
	194: "Temperature",
}

type SmartSummary struct {
	OK            bool          `json:"ok"` // smartctl could read the drive
	Error         string        `json:"error,omitempty"`
	Passed        *bool         `json:"passed,omitempty"` // overall health
	Model         string        `json:"model"`
	Serial        string        `json:"serial"`
	Firmware      string        `json:"firmware"`
	CapacityBytes int64         `json:"capacity_bytes"`
	LogicalBlock  int           `json:"logical_block"`
	PhysicalBlock int           `json:"physical_block"`
	RPM           int           `json:"rpm"`
	TempC         int           `json:"temp_c"`
	PowerOnHours  int           `json:"power_on_hours"`
	Attrs         map[int]int64 `json:"attrs"` // raw values of watchedAttrs
	LongTestMin   int           `json:"long_test_minutes"`
	TestRunning   bool          `json:"test_running"`
	TestRemaining int           `json:"test_remaining_percent"`
	TestStatus    string        `json:"test_status"`
	LastTests     []SelfTest    `json:"last_tests"`
}

type SelfTest struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Passed bool   `json:"passed"`
	Hours  int    `json:"hours"`
	LBA    *int64 `json:"lba,omitempty"`
	// aborted or interrupted: not a result either way
	Aborted bool `json:"aborted"`
}

// Failed reports a self-test that ran and found a problem.
func (t SelfTest) Failed() bool { return !t.Passed && !t.Aborted }

type smartJSON struct {
	Smartctl struct {
		ExitStatus int `json:"exit_status"`
		Messages   []struct {
			String   string `json:"string"`
			Severity string `json:"severity"`
		} `json:"messages"`
	} `json:"smartctl"`
	ModelName    string `json:"model_name"`
	SerialNumber string `json:"serial_number"`
	Firmware     string `json:"firmware_version"`
	UserCapacity struct {
		Bytes int64 `json:"bytes"`
	} `json:"user_capacity"`
	LogicalBlockSize  int `json:"logical_block_size"`
	PhysicalBlockSize int `json:"physical_block_size"`
	RotationRate      int `json:"rotation_rate"`
	SmartStatus       *struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`
	Temperature struct {
		Current int `json:"current"`
	} `json:"temperature"`
	PowerOnTime struct {
		Hours int `json:"hours"`
	} `json:"power_on_time"`
	AtaSmartData struct {
		SelfTest struct {
			Status struct {
				Value            int    `json:"value"`
				String           string `json:"string"`
				RemainingPercent int    `json:"remaining_percent"`
			} `json:"status"`
			PollingMinutes struct {
				Extended int `json:"extended"`
			} `json:"polling_minutes"`
		} `json:"self_test"`
	} `json:"ata_smart_data"`
	AtaSmartAttributes struct {
		Table []struct {
			ID  int `json:"id"`
			Raw struct {
				Value int64 `json:"value"`
			} `json:"raw"`
		} `json:"table"`
	} `json:"ata_smart_attributes"`
	// smartctl -x fills "extended" (the GP log); plain -a fills "standard"
	SelfTestLog struct {
		Standard selfTestTable `json:"standard"`
		Extended selfTestTable `json:"extended"`
	} `json:"ata_smart_self_test_log"`
}

type selfTestTable struct {
	Table []struct {
		Type struct {
			String string `json:"string"`
		} `json:"type"`
		Status struct {
			String string `json:"string"`
			Passed bool   `json:"passed"`
		} `json:"status"`
		LifetimeHours int    `json:"lifetime_hours"`
		LBA           *int64 `json:"lba"`
	} `json:"table"`
}

// smartctlJSON runs smartctl with -j and the given args against dev.
func smartctlJSON(dev string, args ...string) (*smartJSON, []byte, error) {
	a := append([]string{"-j"}, args...)
	a = append(a, dev)
	out, err := exec.Command("smartctl", a...).Output()
	var s smartJSON
	if jerr := json.Unmarshal(out, &s); jerr != nil {
		if err == nil {
			err = jerr
		}
		return nil, out, err
	}
	return &s, out, nil // smartctl exits non-zero for warnings; the JSON is still valid
}

func smartSummary(dev string) *SmartSummary { return smartSummaryOpt(dev, true) }

// smartSummaryOpt reads SMART; noWake leaves a sleeping drive asleep (for the drive list).
func smartSummaryOpt(dev string, noWake bool) *SmartSummary {
	args := []string{"-x"}
	if noWake {
		args = append(args, "-n", "standby")
	}
	s, _, err := smartctlJSON(dev, args...)
	sum := &SmartSummary{Attrs: map[int]int64{}}
	if err != nil || s == nil {
		sum.Error = "smartctl could not read this drive"
		if err != nil {
			sum.Error += ": " + err.Error()
		}
		return sum
	}
	if s.Smartctl.ExitStatus&2 != 0 { // device open failed or in standby
		for _, m := range s.Smartctl.Messages {
			sum.Error = strings.TrimSpace(m.String)
		}
		if sum.Error == "" {
			sum.Error = "drive did not answer"
		}
		return sum
	}
	sum.OK = true
	sum.Model, sum.Serial, sum.Firmware = s.ModelName, s.SerialNumber, s.Firmware
	sum.CapacityBytes = s.UserCapacity.Bytes
	sum.LogicalBlock, sum.PhysicalBlock = s.LogicalBlockSize, s.PhysicalBlockSize
	sum.RPM = s.RotationRate
	sum.TempC = s.Temperature.Current
	sum.PowerOnHours = s.PowerOnTime.Hours
	if s.SmartStatus != nil {
		p := s.SmartStatus.Passed
		sum.Passed = &p
	}
	for _, a := range s.AtaSmartAttributes.Table {
		for _, w := range watchedAttrs {
			if a.ID == w {
				v := a.Raw.Value
				if w == 194 {
					v &= 0xff // low byte is the current temperature on most drives
				}
				sum.Attrs[w] = v
			}
		}
	}
	st := s.AtaSmartData.SelfTest
	sum.LongTestMin = st.PollingMinutes.Extended
	sum.TestStatus = st.Status.String
	// status value 0xF0-0xF9: a test is running (low nibble = tenths remaining)
	if st.Status.Value>>4 == 0xF {
		sum.TestRunning = true
		sum.TestRemaining = st.Status.RemainingPercent
	}
	tbl := s.SelfTestLog.Extended.Table
	if len(tbl) == 0 {
		tbl = s.SelfTestLog.Standard.Table
	}
	for i, t := range tbl {
		if i >= 5 {
			break
		}
		sum.LastTests = append(sum.LastTests, SelfTest{Type: t.Type.String, Status: t.Status.String,
			Passed: t.Status.Passed && !strings.Contains(t.Status.String, "progress"), Hours: t.LifetimeHours, LBA: t.LBA,
			Aborted: strings.Contains(t.Status.String, "borted") || strings.Contains(t.Status.String, "nterrupted")})
	}
	return sum
}
