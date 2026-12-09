package printer

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/printhub-app/printagent/internal/snmp"
)

// fakeWalk builds a small recorded walk: the common objects first, then the lines of the test.
func fakeWalk(t *testing.T, sysObjectID string, lines ...string) snmp.Client {
	t.Helper()
	base := []string{
		`.1.3.6.1.2.1.1.1.0 = STRING: "Test printer"`,
		`.1.3.6.1.2.1.1.2.0 = OID: ` + sysObjectID,
		`.1.3.6.1.2.1.25.3.2.1.2.1 = OID: .1.3.6.1.2.1.25.3.1.5`,
		`.1.3.6.1.2.1.25.3.2.1.3.1 = STRING: "Test model"`,
		`.1.3.6.1.2.1.43.12.1.1.4.1.1 = STRING: "black"`,
		`.1.3.6.1.2.1.43.12.1.1.4.1.2 = STRING: "cyan"`,
	}
	c, err := snmp.ParseWalk(strings.NewReader(strings.Join(append(base, lines...), "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func supplyLines(index, colorant, typ, class, unit, max, level int, descr string) []string {
	p := func(col int, v string) string {
		return ".1.3.6.1.2.1.43.11.1.1." + strconv.Itoa(col) + ".1." + strconv.Itoa(index) + " = " + v
	}
	return []string{
		p(3, "INTEGER: "+strconv.Itoa(colorant)),
		p(4, "INTEGER: "+strconv.Itoa(class)),
		p(5, "INTEGER: "+strconv.Itoa(typ)),
		p(6, `STRING: "`+descr+`"`),
		p(7, "INTEGER: "+strconv.Itoa(unit)),
		p(8, "INTEGER: "+strconv.Itoa(max)),
		p(9, "INTEGER: "+strconv.Itoa(level)),
	}
}

func counterLine(total int) string {
	return ".1.3.6.1.2.1.43.10.2.1.4.1.1 = Counter32: " + strconv.Itoa(total) + "\n.1.3.6.1.2.1.43.10.2.1.3.1.1 = INTEGER: 7"
}

func TestBrotherLevels(t *testing.T) {
	var lines []string
	lines = append(lines, supplyLines(1, 1, 3, 3, 13, -2, -3, "Black Toner Cartridge")...)
	lines = append(lines, supplyLines(2, 0, 9, 3, 7, -2, -3, "Drum Unit")...)
	// Records: 0x63 status, 0x41 drum 44.00 %, 0x6F toner 36.00 %, then the end mark.
	lines = append(lines, ".1.3.6.1.4.1.2435.2.3.9.4.2.1.5.5.8.0 = Hex-STRING: 63 01 04 00 00 00 01 41 01 04 00 00 11 30 6F 01 04 00 00 0E 10 FF")
	r := Read(fakeWalk(t, ".1.3.6.1.4.1.2435.2.3.9.1", lines...), "10.0.0.1", time.Now())

	if len(r.Supplies) != 2 {
		t.Fatalf("supplies = %+v", r.Supplies)
	}
	toner, drum := r.Supplies[0], r.Supplies[1]
	if toner.LevelState != "known" || toner.RemainingPercent == nil || *toner.RemainingPercent != 36 || toner.LevelSource != "brotherMaintenance" {
		t.Errorf("toner = %+v", toner)
	}
	if drum.RemainingPercent == nil || *drum.RemainingPercent != 44 {
		t.Errorf("drum = %+v", drum)
	}
	if len(r.Warnings) != 0 {
		t.Errorf("warnings = %v", r.Warnings)
	}
}

func TestBrotherOldRecordsAreFlags(t *testing.T) {
	records := brotherRecords([]byte{0x11, 0x01, 0x04, 0x00, 0x00, 0x3c, 0xaa, 0x41, 0x01, 0x01, 0x01, 0x6f, 0x01, 0x01, 0x01, 0xff})
	if _, ok := records[brotherDrum]; ok {
		t.Errorf("one-byte records are status flags, not levels: %v", records)
	}
	if records[0x11] != 15530 {
		t.Errorf("records = %v", records)
	}
	if got := brotherRecords([]byte{0x6f, 0x01, 0x04, 0x00}); len(got) != 0 {
		t.Errorf("a truncated record must be ignored, got %v", got)
	}
}

func TestHPPageCounts(t *testing.T) {
	const hp = ".1.3.6.1.4.1.11.2.3.9.1"
	colorSupplies := append(supplyLines(1, 1, 21, 3, 19, 100, 40, "Black Cartridge"), supplyLines(2, 2, 21, 3, 19, 100, 60, "Cyan Cartridge")...)

	color := Read(fakeWalk(t, hp, append(colorSupplies, counterLine(1000),
		".1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.6.0 = INTEGER: 300",
		".1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.7.0 = INTEGER: 700")...), "10.0.0.2", time.Now())
	if pc := color.PageCounters; pc == nil || pc.Total != 1000 || pc.Mono != 300 || pc.Color != 700 {
		t.Errorf("colour printer: %+v", color.PageCounters)
	}

	mono := Read(fakeWalk(t, hp, append(supplyLines(1, 1, 21, 3, 19, 100, 40, "Black Cartridge"), counterLine(5000),
		".1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.6.0 = INTEGER: 5000")...), "10.0.0.3", time.Now())
	if pc := mono.PageCounters; pc == nil || pc.Mono != 5000 || pc.Color != 0 {
		t.Errorf("monochrome printer: %+v", mono.PageCounters)
	}

	wrong := Read(fakeWalk(t, hp, append(colorSupplies, counterLine(1000),
		".1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.6.0 = INTEGER: 300",
		".1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.7.0 = INTEGER: 300")...), "10.0.0.4", time.Now())
	if wrong.PageCounters != nil || len(wrong.Warnings) != 1 {
		t.Errorf("counts that do not add up must be dropped with a warning: %+v %v", wrong.PageCounters, wrong.Warnings)
	}
}

func TestEpsonPageCounts(t *testing.T) {
	const epson = ".1.3.6.1.4.1.1248.1.1.2.1.3.1"
	inks := append(supplyLines(1, 1, 6, 3, 19, 100, 85, "Black Ink Cartridge"), supplyLines(2, 2, 6, 3, 19, 100, 14, "Cyan Ink Cartridge")...)

	r := Read(fakeWalk(t, epson, append(inks, counterLine(3488),
		".1.3.6.1.4.1.1248.1.2.2.27.1.1.3.1.1 = Counter32: 2211",
		".1.3.6.1.4.1.1248.1.2.2.27.1.1.4.1.1 = Counter32: 1277")...), "10.0.0.5", time.Now())
	if pc := r.PageCounters; pc == nil || pc.Total != 3488 || pc.Mono != 2211 || pc.Color != 1277 {
		t.Errorf("Epson colour printer: %+v %v", r.PageCounters, r.Warnings)
	}
}

func TestEnterprise(t *testing.T) {
	cases := map[string]int{".1.3.6.1.4.1.11.2.3.9.1": 11, "1.3.6.1.4.1.2435.2.3.9.1": 2435, ".1.3.6.1.2.1": 0, "": 0}
	for oid, want := range cases {
		if got := enterprise(oid); got != want {
			t.Errorf("enterprise(%q) = %d, want %d", oid, got, want)
		}
	}
}
