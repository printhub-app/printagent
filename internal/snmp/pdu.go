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
	// Bytes 0x80 to 0x9F are control codes in Latin-1 but letters in CP850, the code page of many
	// printers: a Dell 2330dn names its fuser "Unit\x82 de fusion", that is "Unité de fusion".
	if cp850Printable(b) {
		runes := make([]rune, len(b))
		for i, c := range b {
			runes[i] = rune(c)
			if c >= 0x80 {
				runes[i] = cp850High[c-0x80]
			}
		}
		return strings.TrimSpace(string(runes))
	}
	return strings.ToUpper(hex.EncodeToString(b))
}

func cp850Printable(b []byte) bool {
	for _, c := range b {
		if (c < 0x20 && c != '\t' && c != '\n' && c != '\r') || c == 0x7f {
			return false
		}
	}
	return true
}

var cp850High = [128]rune{
	0xc7, 0xfc, 0xe9, 0xe2, 0xe4, 0xe0, 0xe5, 0xe7, 0xea, 0xeb, 0xe8, 0xef, 0xee, 0xec, 0xc4, 0xc5,
	0xc9, 0xe6, 0xc6, 0xf4, 0xf6, 0xf2, 0xfb, 0xf9, 0xff, 0xd6, 0xdc, 0xf8, 0xa3, 0xd8, 0xd7, 0x192,
	0xe1, 0xed, 0xf3, 0xfa, 0xf1, 0xd1, 0xaa, 0xba, 0xbf, 0xae, 0xac, 0xbd, 0xbc, 0xa1, 0xab, 0xbb,
	0x2591, 0x2592, 0x2593, 0x2502, 0x2524, 0xc1, 0xc2, 0xc0, 0xa9, 0x2563, 0x2551, 0x2557, 0x255d, 0xa2, 0xa5, 0x2510,
	0x2514, 0x2534, 0x252c, 0x251c, 0x2500, 0x253c, 0xe3, 0xc3, 0x255a, 0x2554, 0x2569, 0x2566, 0x2560, 0x2550, 0x256c, 0xa4,
	0xf0, 0xd0, 0xca, 0xcb, 0xc8, 0x131, 0xcd, 0xce, 0xcf, 0x2518, 0x250c, 0x2588, 0x2584, 0xa6, 0xcc, 0x2580,
	0xd3, 0xdf, 0xd4, 0xd2, 0xf5, 0xd5, 0xb5, 0xfe, 0xde, 0xda, 0xdb, 0xd9, 0xfd, 0xdd, 0xaf, 0xb4,
	0xad, 0xb1, 0x2017, 0xbe, 0xb6, 0xa7, 0xf7, 0xb8, 0xb0, 0xa8, 0xb7, 0xb9, 0xb3, 0xb2, 0x25a0, 0xa0,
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
