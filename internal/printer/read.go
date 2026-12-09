package printer

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/printhub-app/printagent/internal/snmp"
)

type Reading struct {
	Address     string    `json:"address"`
	CollectedAt time.Time `json:"collectedAt"`
	Reachable   bool      `json:"reachable"`
	Device      Device    `json:"device"`
	Counters    []Counter `json:"counters"`
	Supplies    []Supply  `json:"supplies"`
	// Black and colour pages from a vendor MIB, sent only when they add up to the Printer-MIB total.
	PageCounters *PageCounters `json:"pageCounters,omitempty"`
	Warnings     []string      `json:"warnings,omitempty"`
}

type PageCounters struct {
	Total int64 `json:"total"`
	Mono  int64 `json:"mono"`
	Color int64 `json:"color"`
}

type Device struct {
	SysName       string   `json:"sysName,omitempty"`
	SysDescr      string   `json:"sysDescr,omitempty"`
	SysObjectID   string   `json:"sysObjectId,omitempty"`
	Location      string   `json:"location,omitempty"`
	UptimeSeconds int64    `json:"uptimeSeconds,omitempty"`
	PrinterIndex  int      `json:"printerIndex,omitempty"`
	Model         string   `json:"model,omitempty"`
	SerialNumber  string   `json:"serialNumber,omitempty"`
	DeviceStatus  string   `json:"deviceStatus,omitempty"`
	PrinterStatus string   `json:"printerStatus,omitempty"`
	Errors        []string `json:"errors,omitempty"`
}

type Counter struct {
	Marker       int    `json:"marker"`
	Unit         string `json:"unit"`
	LifeCount    int64  `json:"lifeCount"`
	PowerOnCount *int64 `json:"powerOnCount,omitempty"`
}

type Supply struct {
	Index            int    `json:"index"`
	Description      string `json:"description"`
	Type             string `json:"type"`
	Class            string `json:"class"`
	Colorant         string `json:"colorant,omitempty"`
	Unit             string `json:"unit"`
	MaxCapacity      int64  `json:"maxCapacity"`
	Level            int64  `json:"level"`
	LevelState       string `json:"levelState"`
	RemainingPercent *int   `json:"remainingPercent,omitempty"`
	// Set when the level comes from a vendor MIB instead of the Printer-MIB.
	LevelSource string `json:"levelSource,omitempty"`
}

var errStop = errors.New("stop")

// Probe tells whether the device at the other end of c answers SNMP and implements the Printer-MIB.
func Probe(c snmp.Client) (sysDescr, sysName string, isPrinter bool, err error) {
	vals, err := c.Get(oidSysDescr, oidSysName)
	if err != nil {
		return "", "", false, err
	}
	if len(vals) < 2 || vals[0].Missing() {
		return "", "", false, errors.New("no sysDescr")
	}
	next, err := c.GetNext(OIDPrinterMIB)
	if err == nil && strings.HasPrefix(next.OID, "."+OIDPrinterMIB+".") {
		isPrinter = true
	}
	return vals[0].String(), vals[1].String(), isPrinter, nil
}

func Read(c snmp.Client, address string, now time.Time) Reading {
	r := Reading{Address: address, CollectedAt: now.UTC(), Counters: []Counter{}, Supplies: []Supply{}}
	get := func(oid string) (snmp.PDU, bool) { return getOne(c, &r, oid) }

	descr, ok := get(oidSysDescr)
	if !ok {
		r.Warnings = append(r.Warnings, "no answer to sysDescr: wrong address, community or SNMP version")
		return r
	}
	r.Reachable = true
	r.Device.SysDescr = descr.String()
	if p, ok := get(oidSysObjectID); ok {
		r.Device.SysObjectID = p.String()
	}
	if p, ok := get(oidSysUpTime); ok {
		r.Device.UptimeSeconds = p.Int / 100
	}
	if p, ok := get(oidSysName); ok {
		r.Device.SysName = p.String()
	}
	if p, ok := get(oidSysLocation); ok {
		r.Device.Location = p.String()
	}

	idx := printerIndex(c)
	r.Device.PrinterIndex = idx
	suffix := "." + strconv.Itoa(idx)
	if p, ok := get(oidHrDeviceDescr + suffix); ok {
		r.Device.Model = p.String()
	}
	if p, ok := get(oidHrDeviceStatus + suffix); ok {
		r.Device.DeviceStatus = label(deviceStatus, p.Int)
	}
	if p, ok := get(oidHrPrinterStatus + suffix); ok {
		r.Device.PrinterStatus = label(printerStatus, p.Int)
	}
	if p, ok := get(oidHrPrinterErrors + suffix); ok {
		r.Device.Errors = decodeErrors(p.Bytes)
	}
	if p, ok := get(oidPrtSerial + suffix); ok {
		r.Device.SerialNumber = p.String()
	}

	r.Counters = readCounters(c, idx, &r)
	r.Supplies = readSupplies(c, idx, &r)
	readVendor(c, &r)
	if r.Device.Model == "" && r.Device.SerialNumber == "" && len(r.Counters) == 0 {
		r.Warnings = append(r.Warnings, "no model, serial number or counter: incomplete reading (printer busy, or walk cut short)")
	}
	return r
}

func getOne(c snmp.Client, r *Reading, oid string) (snmp.PDU, bool) {
	vals, err := c.Get(oid)
	if err != nil {
		r.Warnings = append(r.Warnings, fmt.Sprintf("get %s: %v", oid, err))
		return snmp.PDU{}, false
	}
	if len(vals) == 0 || vals[0].Missing() {
		return snmp.PDU{}, false
	}
	return vals[0], true
}

func printerIndex(c snmp.Client) int {
	idx := 1
	_ = c.Walk(oidHrDeviceType, func(p snmp.PDU) error {
		if p.Kind == snmp.KindOID && p.Text == oidHrDevicePrinter {
			if i, ok := lastArc(p.OID); ok {
				idx = i
			}
			return errStop
		}
		return nil
	})
	return idx
}

type cell struct {
	col   int
	index []int
	pdu   snmp.PDU
}

func walkTable(c snmp.Client, root string, r *Reading) []cell {
	var cells []cell
	prefix := "." + root + "."
	err := c.Walk(root, func(p snmp.PDU) error {
		if !strings.HasPrefix(p.OID, prefix) {
			return nil
		}
		parts := strings.Split(strings.TrimPrefix(p.OID, prefix), ".")
		nums := make([]int, 0, len(parts))
		for _, s := range parts {
			n, err := strconv.Atoi(s)
			if err != nil {
				return nil
			}
			nums = append(nums, n)
		}
		if len(nums) < 2 {
			return nil
		}
		cells = append(cells, cell{col: nums[0], index: nums[1:], pdu: p})
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		r.Warnings = append(r.Warnings, fmt.Sprintf("walk %s: %v", root, err))
	}
	return cells
}

func readCounters(c snmp.Client, idx int, r *Reading) []Counter {
	byMarker := map[int]*Counter{}
	for _, cl := range walkTable(c, oidPrtMarkerEntry, r) {
		if len(cl.index) != 2 || cl.index[0] != idx {
			continue
		}
		m := byMarker[cl.index[1]]
		if m == nil {
			m = &Counter{Marker: cl.index[1]}
			byMarker[cl.index[1]] = m
		}
		switch cl.col {
		case 3:
			m.Unit = label(counterUnit, cl.pdu.Int)
		case 4:
			m.LifeCount = cl.pdu.Int
		case 5:
			v := cl.pdu.Int
			m.PowerOnCount = &v
		}
	}
	out := make([]Counter, 0, len(byMarker))
	for _, m := range byMarker {
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Marker < out[j].Marker })
	return out
}

func readSupplies(c snmp.Client, idx int, r *Reading) []Supply {
	colorants := map[int]string{}
	for _, cl := range walkTable(c, oidPrtColorantEntry, r) {
		if cl.col == 4 && len(cl.index) == 2 && cl.index[0] == idx {
			colorants[cl.index[1]] = cl.pdu.String()
		}
	}
	bySupply := map[int]*Supply{}
	colorantOf := map[int]int{}
	for _, cl := range walkTable(c, oidPrtSuppliesEntry, r) {
		if len(cl.index) != 2 || cl.index[0] != idx {
			continue
		}
		s := bySupply[cl.index[1]]
		if s == nil {
			s = &Supply{Index: cl.index[1]}
			bySupply[cl.index[1]] = s
		}
		switch cl.col {
		case 3:
			colorantOf[s.Index] = int(cl.pdu.Int)
		case 4:
			s.Class = label(supplyClass, cl.pdu.Int)
		case 5:
			s.Type = label(supplyType, cl.pdu.Int)
		case 6:
			s.Description = cl.pdu.String()
		case 7:
			s.Unit = label(supplyUnit, cl.pdu.Int)
		case 8:
			s.MaxCapacity = cl.pdu.Int
		case 9:
			s.Level = cl.pdu.Int
		}
	}
	out := make([]Supply, 0, len(bySupply))
	for _, s := range bySupply {
		s.Colorant = colorants[colorantOf[s.Index]]
		s.LevelState, s.RemainingPercent = levelOf(s.Level, s.MaxCapacity)
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

// levelOf follows RFC 3805: -1 unrestricted, -2 unknown, -3 "some remaining". For a receptacle
// (waste toner) the level is the space left, so the percentage is the remaining capacity.
func levelOf(level, max int64) (string, *int) {
	switch {
	case level == -1:
		return "unrestricted", nil
	case level == -2:
		return "unknown", nil
	case level == -3:
		return "someRemaining", nil
	case level < 0:
		return "unknown", nil
	}
	if max <= 0 {
		return "known", nil
	}
	pct := int(math.Round(float64(level) * 100 / float64(max)))
	if pct > 100 {
		pct = 100
	}
	return "known", &pct
}

func lastArc(oid string) (int, bool) {
	i := strings.LastIndexByte(oid, '.')
	if i < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(oid[i+1:])
	return n, err == nil
}
