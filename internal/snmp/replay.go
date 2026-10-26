package snmp

import (
	"bufio"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// replay answers requests from a walk recorded with Net-SNMP (snmpwalk -ObentU), so readings
// can be developed and tested against real printers without being on site.
type replay struct {
	entries []entry
}

type entry struct {
	key []uint64
	pdu PDU
}

func OpenReplay(path string) (Client, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseWalk(f)
}

func ParseWalk(r io.Reader) (Client, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var entries []entry
	var oid, raw string
	flush := func() {
		if oid == "" {
			return
		}
		if p, ok := parseValue(oid, raw); ok {
			if key, ok := parseOID(oid); ok {
				entries = append(entries, entry{key: key, pdu: p})
			}
		}
		oid, raw = "", ""
	}
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if isOIDLine(line) {
			flush()
			i := strings.Index(line, " = ")
			if i < 0 {
				continue
			}
			oid, raw = normalize(line[:i]), line[i+3:]
			continue
		}
		if oid != "" {
			// Values that contain line breaks continue on the following lines.
			raw += "\n" + line
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	flush()
	if len(entries) == 0 {
		return nil, errors.New("no SNMP values found in the walk file")
	}
	sort.SliceStable(entries, func(i, j int) bool { return compareOID(entries[i].key, entries[j].key) < 0 })
	return &replay{entries: entries}, nil
}

func isOIDLine(line string) bool {
	return len(line) > 2 && line[0] == '.' && line[1] >= '0' && line[1] <= '9' && strings.Contains(line, " = ")
}

func parseValue(oid, raw string) (PDU, bool) {
	p := PDU{OID: oid}
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "No Such") || strings.HasPrefix(raw, "No more variables") {
		return p, false
	}
	if raw == `""` {
		p.Kind = KindString
		return p, true
	}
	typ, val, found := strings.Cut(raw, ": ")
	if !found {
		// snmpwalk -Ot prints time ticks as a bare number.
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			p.Kind = KindInt
			p.Int = n
			return p, true
		}
		typ, val = strings.TrimSuffix(raw, ":"), ""
	}
	switch typ {
	case "STRING":
		p.Kind = KindString
		p.Bytes = []byte(unquote(val))
	case "Hex-STRING", "BITS":
		p.Kind = KindString
		p.Bytes = hexBytes(val)
	case "INTEGER", "Counter32", "Counter64", "Gauge32", "Unsigned32", "UInteger32", "Timeticks":
		n, ok := firstNumber(val)
		if !ok {
			return p, false
		}
		p.Kind = KindInt
		p.Int = n
	case "OID":
		p.Kind = KindOID
		p.Text = normalize(strings.TrimSpace(val))
	default:
		p.Kind = KindOther
		p.Text = strings.TrimSpace(val)
	}
	return p, true
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(s)
}

func hexBytes(s string) []byte {
	var out []byte
	for _, tok := range strings.Fields(s) {
		if len(tok) != 2 {
			break
		}
		b, err := hex.DecodeString(tok)
		if err != nil {
			break
		}
		out = append(out, b...)
	}
	return out
}

// firstNumber reads "14", "running(2)" or "(8640000) 1 day, 0:00:00.00" alike.
func firstNumber(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if open := strings.IndexByte(s, '('); open >= 0 {
		if end := strings.IndexByte(s[open:], ')'); end > 0 {
			if n, err := strconv.ParseInt(s[open+1:open+end], 10, 64); err == nil {
				return n, true
			}
		}
	}
	end := 0
	for end < len(s) && (s[end] == '-' || (s[end] >= '0' && s[end] <= '9')) {
		end++
	}
	n, err := strconv.ParseInt(s[:end], 10, 64)
	return n, err == nil
}

func (r *replay) find(key []uint64) (int, bool) {
	i := sort.Search(len(r.entries), func(i int) bool { return compareOID(r.entries[i].key, key) >= 0 })
	return i, i < len(r.entries) && compareOID(r.entries[i].key, key) == 0
}

func (r *replay) Get(oids ...string) ([]PDU, error) {
	if err := check(oids...); err != nil {
		return nil, err
	}
	out := make([]PDU, len(oids))
	for i, o := range oids {
		out[i] = PDU{OID: normalize(o)}
		if key, ok := parseOID(o); ok {
			if j, found := r.find(key); found {
				out[i] = r.entries[j].pdu
			}
		}
	}
	return out, nil
}

func (r *replay) GetNext(oid string) (PDU, error) {
	if err := check(oid); err != nil {
		return PDU{}, err
	}
	key, ok := parseOID(oid)
	if !ok {
		return PDU{OID: normalize(oid)}, nil
	}
	i, found := r.find(key)
	if found {
		i++
	}
	if i >= len(r.entries) {
		return PDU{OID: normalize(oid)}, nil
	}
	return r.entries[i].pdu, nil
}

func (r *replay) Walk(root string, fn func(PDU) error) error {
	if err := check(root); err != nil {
		return err
	}
	key, ok := parseOID(root)
	if !ok {
		return nil
	}
	i, _ := r.find(key)
	for ; i < len(r.entries); i++ {
		e := r.entries[i]
		if len(e.key) <= len(key) || compareOID(e.key[:len(key)], key) != 0 {
			break
		}
		if err := fn(e.pdu); err != nil {
			return err
		}
	}
	return nil
}

func (r *replay) Close() error { return nil }
