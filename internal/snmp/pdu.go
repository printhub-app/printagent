package snmp

import (
	"bytes"
	"encoding/hex"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Kind int

const (
	KindMissing Kind = iota
	KindString
	KindInt
	KindOID
	KindOther
)

type PDU struct {
	OID   string
	Kind  Kind
	Bytes []byte
	Int   int64
	Text  string
}

func (p PDU) Missing() bool { return p.Kind == KindMissing }

func (p PDU) String() string {
	switch p.Kind {
	case KindString:
		return printable(p.Bytes)
	case KindInt:
		return strconv.FormatInt(p.Int, 10)
	case KindOID, KindOther:
		return p.Text
	}
	return ""
}

func printable(b []byte) string {
	// Printers often pad fixed-size strings with NUL bytes.
	b = bytes.TrimRight(b, "\x00")
	if utf8.Valid(b) && allPrintable(string(b)) {
		return strings.TrimSpace(string(b))
	}
	if latin1Printable(b) {
		runes := make([]rune, len(b))
		for i, c := range b {
			runes[i] = rune(c)
		}
		return strings.TrimSpace(string(runes))
	}
	return strings.ToUpper(hex.EncodeToString(b))
}

func allPrintable(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) && !unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func latin1Printable(b []byte) bool {
	for _, c := range b {
		if !(c >= 0x20 && c <= 0x7e) && c < 0xa0 && c != '\t' && c != '\n' && c != '\r' {
			return false
		}
	}
	return true
}

func normalize(oid string) string {
	if oid == "" || oid[0] == '.' {
		return oid
	}
	return "." + oid
}

func parseOID(oid string) ([]uint64, bool) {
	parts := strings.Split(strings.TrimPrefix(oid, "."), ".")
	out := make([]uint64, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

func compareOID(a, b []uint64) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return len(a) - len(b)
}
