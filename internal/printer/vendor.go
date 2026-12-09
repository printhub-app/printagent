package printer

import (
	"fmt"
	"strings"

	"github.com/printhub-app/printagent/internal/snmp"
)

// Vendor objects, each one listed in the allowlist of the snmp package.
const (
	oidBrotherMaintenance = "1.3.6.1.4.1.2435.2.3.9.4.2.1.5.5.8.0"
	oidHPMonoPages        = "1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.6.0"
	oidHPColorPages       = "1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.7.0"
	oidEpsonMonoPages     = "1.3.6.1.4.1.1248.1.2.2.27.1.1.3.1.1"
	oidEpsonColorPages    = "1.3.6.1.4.1.1248.1.2.2.27.1.1.4.1.1"

	enterpriseHP      = 11
	enterpriseEpson   = 1248
	enterpriseBrother = 2435
)

// Codes of the Brother maintenance records, in hundredths of a percent of life left. Checked on
// site: a drum at 21972 pages out of 50000 in the Printer-MIB reads 4400 under 0x41.
const (
	brotherBlackToner = 0x6f
	brotherDrum       = 0x41
)

func readVendor(c snmp.Client, r *Reading) {
	switch enterprise(r.Device.SysObjectID) {
	case enterpriseBrother:
		readBrother(c, r)
	case enterpriseHP:
		readPageCounts(c, r, "HP", oidHPMonoPages, oidHPColorPages)
	case enterpriseEpson:
		readPageCounts(c, r, "Epson", oidEpsonMonoPages, oidEpsonColorPages)
	}
}

func enterprise(sysObjectID string) int {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(sysObjectID, "."), "1.3.6.1.4.1.")
	if !ok {
		return 0
	}
	n := 0
	for _, ch := range rest {
		if ch < '0' || ch > '9' {
			break
		}
		n = n*10 + int(ch-'0')
	}
	return n
}

// Brother printers report "some toner remaining" in the Printer-MIB and keep the actual level in
// brInfoMaintenance. Older models (HL-5380DN) only put one-byte status flags there.
func readBrother(c snmp.Client, r *Reading) {
	p, ok := getOne(c, r, oidBrotherMaintenance)
	if !ok {
		return
	}
	records := brotherRecords(p.Bytes)
	if v, ok := records[brotherBlackToner]; ok {
		setVendorLevel(r.Supplies, isBlackToner, v, "brotherMaintenance")
	}
	if v, ok := records[brotherDrum]; ok && count(r.Supplies, isDrum) == 1 {
		setVendorLevel(r.Supplies, isDrum, v, "brotherMaintenance")
	}
}

// brotherRecords decodes records made of a code, 0x01, a length and a big-endian value, up to
// 0xFF. Only four-byte values are levels.
func brotherRecords(b []byte) map[byte]int64 {
	out := map[byte]int64{}
	for i := 0; i+3 <= len(b) && b[i] != 0xff; {
		code, size := b[i], int(b[i+2])
		if b[i+1] != 0x01 || i+3+size > len(b) {
			break
		}
		if size == 4 {
			var v int64
			for _, x := range b[i+3 : i+7] {
				v = v<<8 | int64(x)
			}
			out[code] = v
		}
		i += 3 + size
	}
	return out
}

func isBlackToner(s Supply) bool {
	return (s.Type == "toner" || s.Type == "tonerCartridge") && s.Class == "consumed" &&
		(s.Colorant == "" || strings.EqualFold(s.Colorant, "black"))
}

func isDrum(s Supply) bool { return s.Type == "opc" }

func count(supplies []Supply, match func(Supply) bool) int {
	n := 0
	for _, s := range supplies {
		if match(s) {
			n++
		}
	}
	return n
}

// setVendorLevel fills the first matching supply the Printer-MIB left without a percentage.
func setVendorLevel(supplies []Supply, match func(Supply) bool, hundredths int64, source string) {
	if hundredths < 0 || hundredths > 10000 {
		return
	}
	for i := range supplies {
		if match(supplies[i]) && supplies[i].RemainingPercent == nil {
			pct := int((hundredths + 50) / 100)
			supplies[i].RemainingPercent = &pct
			supplies[i].LevelState = "known"
			supplies[i].LevelSource = source
			return
		}
	}
}

// readPageCounts reads the black and colour page counts cost per page billing needs, from a vendor
// MIB. Checked on site: on a monochrome HP M426fdn the black count equals the Printer-MIB total and
// the colour object does not exist; on colour HP models both add up to the total; on an Epson
// AM-C4000, copying one black page raised the black count by one. The values are still kept only
// when they add up, and when a printer without colour supplies shows no colour page.
func readPageCounts(c snmp.Client, r *Reading, brand, monoOID, colorOID string) {
	vals, err := c.Get(monoOID, colorOID)
	if err != nil {
		r.Warnings = append(r.Warnings, fmt.Sprintf("get %s page counts: %v", brand, err))
		return
	}
	if len(vals) != 2 || vals[0].Kind != snmp.KindInt {
		return
	}
	mono, color := vals[0].Int, int64(0)
	if vals[1].Kind == snmp.KindInt {
		color = vals[1].Int
	}
	total := pageTotal(r.Counters)
	tolerance := max(total/100, 50)
	diff := mono + color - total
	if total <= 0 || diff < -tolerance || diff > tolerance || (color > 0 && !hasColorSupply(r.Supplies)) {
		r.Warnings = append(r.Warnings, fmt.Sprintf("%s page counts ignored: black %d + colour %d against a total of %d", brand, mono, color, total))
		return
	}
	r.PageCounters = &PageCounters{Total: total, Mono: mono, Color: color}
}

func pageTotal(counters []Counter) int64 {
	var total int64
	for _, c := range counters {
		if (c.Unit == "impressions" || c.Unit == "sheets") && c.LifeCount > total {
			total = c.LifeCount
		}
	}
	return total
}

func hasColorSupply(supplies []Supply) bool {
	for _, s := range supplies {
		colorant := strings.ToLower(s.Colorant)
		if strings.Contains(colorant, "cyan") || strings.Contains(colorant, "magenta") || strings.Contains(colorant, "yellow") {
			return true
		}
	}
	return false
}
