package printer

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/printhub-app/printagent/internal/snmp"
)

func TestReadSample(t *testing.T) {
	c, err := snmp.OpenReplay("testdata/hp-e60155.snmpwalk")
	if err != nil {
		t.Fatal(err)
	}
	r := Read(c, "10.0.0.12", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))

	if !r.Reachable || len(r.Warnings) != 0 {
		t.Fatalf("reachable=%v warnings=%v", r.Reachable, r.Warnings)
	}
	d := r.Device
	checks := map[string][2]string{
		"model":         {d.Model, "HP LaserJet E60155"},
		"serial":        {d.SerialNumber, "CNTEST0001"},
		"sysName":       {d.SysName, "NPI8A1B2C"},
		"location":      {d.Location, "Accueil\n2e etage"},
		"deviceStatus":  {d.DeviceStatus, "warning"},
		"printerStatus": {d.PrinterStatus, "idle"},
		"errors":        {strings.Join(d.Errors, ","), "lowToner"},
	}
	for name, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s = %q, want %q", name, c[0], c[1])
		}
	}
	if d.PrinterIndex != 2 || d.UptimeSeconds != 86400 {
		t.Errorf("printerIndex=%d uptime=%d", d.PrinterIndex, d.UptimeSeconds)
	}

	if len(r.Counters) != 1 || r.Counters[0].LifeCount != 128960 || r.Counters[0].Unit != "impressions" ||
		r.Counters[0].PowerOnCount == nil || *r.Counters[0].PowerOnCount != 2210 {
		t.Errorf("counters = %+v", r.Counters)
	}

	if len(r.Supplies) != 2 {
		t.Fatalf("supplies = %+v", r.Supplies)
	}
	black, waste := r.Supplies[0], r.Supplies[1]
	if black.Description != "Black Cartridge HP W9004MC" || black.Type != "tonerCartridge" || black.Class != "consumed" ||
		black.Colorant != "black" || black.Unit != "percent" || black.RemainingPercent == nil || *black.RemainingPercent != 14 {
		t.Errorf("black = %+v", black)
	}
	if waste.Description != "Toner Collection Unit" || waste.Type != "wasteToner" || waste.Class != "receptacle" ||
		waste.LevelState != "someRemaining" || waste.RemainingPercent != nil || waste.Colorant != "" {
		t.Errorf("waste = %+v", waste)
	}

	out, _ := json.Marshal(r)
	if strings.Contains(string(out), "Jean Dupont") {
		t.Error("sysContact must never be collected")
	}
}

func TestUnreachable(t *testing.T) {
	c, _ := snmp.ParseWalk(strings.NewReader(".1.3.6.1.2.1.43.5.1.1.17.1 = STRING: \"X\"\n"))
	r := Read(c, "10.0.0.99", time.Now())
	if r.Reachable || len(r.Warnings) == 0 {
		t.Errorf("a device without sysDescr should be reported unreachable: %+v", r)
	}
}

func TestIncomplete(t *testing.T) {
	// A walk cut short after the system group, before the host resources and the Printer-MIB.
	c, _ := snmp.ParseWalk(strings.NewReader(".1.3.6.1.2.1.1.1.0 = STRING: \"Test printer\"\n.1.3.6.1.2.1.1.5.0 = STRING: \"NPI000001\"\n"))
	r := Read(c, "10.0.0.98", time.Now())
	if !r.Reachable || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "incomplete reading") {
		t.Errorf("a printer without model, serial number or counter should be flagged incomplete: %+v", r)
	}
}

func TestLevelOf(t *testing.T) {
	pct := func(p *int) int {
		if p == nil {
			return -1
		}
		return *p
	}
	cases := []struct {
		level, max int64
		state      string
		pct        int
	}{
		{14, 100, "known", 14},
		{3000, 12000, "known", 25},
		{5, 0, "known", -1},
		{-1, 100, "unrestricted", -1},
		{-2, 100, "unknown", -1},
		{-3, 100, "someRemaining", -1},
		{150, 100, "known", 100},
	}
	for _, c := range cases {
		state, p := levelOf(c.level, c.max)
		if state != c.state || pct(p) != c.pct {
			t.Errorf("levelOf(%d, %d) = %s %d, want %s %d", c.level, c.max, state, pct(p), c.state, c.pct)
		}
	}
}
