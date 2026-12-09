package snmp

import (
	"errors"
	"strings"
	"testing"

	"github.com/gosnmp/gosnmp"
)

func TestAllowed(t *testing.T) {
	cases := map[string]bool{
		"1.3.6.1.2.1.1.1.0":            true,
		".1.3.6.1.2.1.43.11.1.1.9.1.1": true,
		"1.3.6.1.2.1.25.3.2.1.3.1":     true,
		"1.3.6.1.2.1.43":               true,
		"1.3.6.1.2.1.2.2.1.6.1":        false, // interfaces
		"1.3.6.1.2.1.25.4.2.1.2":       false, // running software
		"1.3.6.1.2.1.430":              false, // prefix trap: 430 is not under 43
		"1.3.6.1.4.1.11.2.3.9.4":       false,

		"1.3.6.1.4.1.2435.2.3.9.4.2.1.5.5.8.0":  true,  // Brother maintenance records
		"1.3.6.1.4.1.2435.2.3.9.4.2.1.5.5.1.0":  false, // other Brother objects stay out
		"1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.6.0":  true,  // HP black pages
		"1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.7.0":  true,  // HP colour pages
		"1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.60.0": false,
	}
	for oid, want := range cases {
		if got := Allowed(oid); got != want {
			t.Errorf("Allowed(%s) = %v, want %v", oid, got, want)
		}
	}
}

const walk = `.1.3.6.1.2.1.1.1.0 = STRING: "HP \"ETHERNET\" MULTI"
.1.3.6.1.2.1.1.3.0 = Timeticks: (8640000) 1 day, 0:00:00.00
.1.3.6.1.2.1.1.3.1 = 8640000
.1.3.6.1.2.1.1.6.0 = STRING: "Accueil
2e etage"
.1.3.6.1.2.1.2.1.0 = INTEGER: 2
.1.3.6.1.2.1.43.5.1.1.17.1 = Hex-STRING: 43 4E 4D 42 00 00
.1.3.6.1.2.1.43.11.1.1.9.1.1 = INTEGER: running(14)
.1.3.6.1.2.1.43.11.1.1.9.1.2 = INTEGER: -3
.1.3.6.1.2.1.43.11.1.1.9.1.3 = No Such Instance currently exists at this OID
`

func TestReplay(t *testing.T) {
	c, err := ParseWalk(strings.NewReader(walk))
	if err != nil {
		t.Fatal(err)
	}
	vals, err := c.Get("1.3.6.1.2.1.1.1.0", "1.3.6.1.2.1.1.3.0", "1.3.6.1.2.1.1.6.0", "1.3.6.1.2.1.43.5.1.1.17.1", "1.3.6.1.2.1.1.5.0")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`HP "ETHERNET" MULTI`, "8640000", "Accueil\n2e etage", "CNMB", ""}
	for i, w := range want {
		if got := vals[i].String(); got != w {
			t.Errorf("value %d = %q, want %q", i, got, w)
		}
	}
	if !vals[4].Missing() {
		t.Error("absent OID should be reported missing")
	}
	if bare, _ := c.Get("1.3.6.1.2.1.1.3.1"); bare[0].Kind != KindInt || bare[0].Int != 8640000 {
		t.Errorf("a bare number (snmpwalk -Ot) should read as an integer, got %+v", bare[0])
	}

	var levels []int64
	if err := c.Walk("1.3.6.1.2.1.43.11.1.1.9", func(p PDU) error { levels = append(levels, p.Int); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(levels) != 2 || levels[0] != 14 || levels[1] != -3 {
		t.Errorf("levels = %v, want [14 -3]", levels)
	}

	next, _ := c.GetNext("1.3.6.1.2.1.43")
	if next.OID != ".1.3.6.1.2.1.43.5.1.1.17.1" {
		t.Errorf("GetNext landed on %s", next.OID)
	}

	if err := c.Walk("1.3.6.1.2.1.2", func(PDU) error { return nil }); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("walking interfaces should be refused, got %v", err)
	}
	if _, err := c.Get("1.3.6.1.2.1.2.1.0"); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("reading interfaces should be refused, got %v", err)
	}
}

func TestPrintableLatin1(t *testing.T) {
	if got := printable([]byte("Bureau 2\xe8me")); got != "Bureau 2ème" {
		t.Errorf("got %q", got)
	}
	if got := printable([]byte("Unit\x82 de fusion")); got != "Unité de fusion" {
		t.Errorf("CP850 text should be decoded, got %q", got)
	}
	if got := printable([]byte{0x01, 0x02}); got != "0102" {
		t.Errorf("binary value should be hex, got %q", got)
	}
}

// An SNMPv1 agent fails a whole request for one missing object: the others are asked again one by one.
func TestGetEachSNMPv1MissingObject(t *testing.T) {
	const present, missing = ".1.3.6.1.2.1.1.1.0", ".1.3.6.1.2.1.1.9.0"
	requests := 0
	get := func(oids []string) (*gosnmp.SnmpPacket, error) {
		requests++
		for _, o := range oids {
			if normalize(o) == missing {
				return &gosnmp.SnmpPacket{Error: gosnmp.NoSuchName}, nil
			}
		}
		vars := make([]gosnmp.SnmpPDU, len(oids))
		for i, o := range oids {
			vars[i] = gosnmp.SnmpPDU{Name: o, Type: gosnmp.Integer, Value: 7}
		}
		return &gosnmp.SnmpPacket{Variables: vars}, nil
	}
	vals, err := getEach(get, []string{present, missing})
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != 2 || vals[0].Int != 7 || !vals[1].Missing() || vals[1].OID != missing {
		t.Fatalf("got %+v", vals)
	}
	if requests != 3 {
		t.Errorf("%d requests, want 3", requests)
	}
}
