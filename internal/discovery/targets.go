package discovery

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strings"
)

var ErrTooMany = errors.New("trop d'adresses")

// Targets are what the agent is told to query: IPv4 addresses, given one by one or as ranges, and
// host names. A name is resolved at each round, since printers known by name are often the ones
// whose address changes (DHCP).
type Targets struct {
	Addrs []netip.Addr
	Names []string
}

// Parse sorts IPv4 addresses, CIDR ranges and host names, and expands the ranges. It refuses to go
// beyond max addresses, so that a typo such as /16 instead of /24 cannot launch a huge scan. A
// name is never a range: "imprimante.local/24" is refused.
func Parse(specs []string, max int) (Targets, error) {
	var t Targets
	seen := map[netip.Addr]bool{}
	seenName := map[string]bool{}
	add := func(a netip.Addr) error {
		if seen[a] {
			return nil
		}
		if len(t.Addrs) >= max {
			return fmt.Errorf("%w : plus de %d", ErrTooMany, max)
		}
		seen[a] = true
		t.Addrs = append(t.Addrs, a)
		return nil
	}
	for _, s := range specs {
		s = strings.TrimSpace(s)
		switch {
		case strings.Contains(s, "/"):
			p, err := netip.ParsePrefix(s)
			if err != nil || !p.Addr().Is4() {
				return Targets{}, fmt.Errorf("plage IPv4 invalide : %q", s)
			}
			p = p.Masked()
			if hostCount(p) > max {
				return Targets{}, fmt.Errorf("%w : %s compte %d adresses (limite %d, option -max-hosts)", ErrTooMany, s, rangeSize(p), max)
			}
			size := int(rangeSize(p))
			a := p.Addr()
			for i := 0; i < size; i, a = i+1, a.Next() {
				if p.Bits() <= 30 && (i == 0 || i == size-1) {
					continue
				}
				if err := add(a); err != nil {
					return Targets{}, err
				}
			}
		case looksLikeAddress(s):
			a, err := netip.ParseAddr(s)
			if err != nil || !a.Is4() {
				return Targets{}, fmt.Errorf("adresse IPv4 invalide : %q", s)
			}
			if err := add(a); err != nil {
				return Targets{}, err
			}
		default:
			name, err := hostName(s)
			if err != nil {
				return Targets{}, err
			}
			if !seenName[name] {
				seenName[name] = true
				t.Names = append(t.Names, name)
			}
		}
	}
	return t, nil
}

// rangeSize is the number of addresses in an IPv4 range, counted in 64 bits: a /0 does not fit in
// the int of a 32-bit ARM machine.
func rangeSize(p netip.Prefix) int64 { return int64(1) << (32 - p.Bits()) }

// hostCount is the number of addresses Parse would query in an IPv4 range, at most MaxInt: the
// network and broadcast addresses are left out.
func hostCount(p netip.Prefix) int {
	n := rangeSize(p) - 2
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(max(n, 0))
}

// looksLikeAddress tells an address, valid or not, from a host name: IPv6 has colons, and the last
// label of a name is never all digits.
func looksLikeAddress(s string) bool {
	if strings.Contains(s, ":") {
		return true
	}
	last := s[strings.LastIndex(s, ".")+1:]
	return last != "" && strings.Trim(last, "0123456789") == ""
}

// hostName checks a host name (letters, digits and hyphens, dot-separated labels) and returns it in
// lower case, without a final dot.
func hostName(s string) (string, error) {
	name := strings.ToLower(strings.TrimSuffix(s, "."))
	if name == "" || len(name) > 253 {
		return "", fmt.Errorf("nom d'hôte invalide : %q", s)
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("nom d'hôte invalide : %q", s)
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return "", fmt.Errorf("nom d'hôte invalide : %q", s)
			}
		}
	}
	return name, nil
}

// ParseExclude reads the addresses and ranges to leave out. Host names are refused: their address
// changes, which is the very reason they are given as names.
func ParseExclude(specs []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range specs {
		s = strings.TrimSpace(s)
		if !strings.Contains(s, "/") {
			s += "/32"
		}
		p, err := netip.ParsePrefix(s)
		if err != nil || !p.Addr().Is4() {
			return nil, fmt.Errorf("exclusion invalide : %q (adresse ou plage IPv4)", strings.TrimSuffix(s, "/32"))
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// Excluded tells whether a falls in one of the excluded ranges.
func Excluded(a netip.Addr, exclude []netip.Prefix) bool {
	for _, p := range exclude {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Lookup resolves a host name to its first IPv4 address.
func Lookup(ctx context.Context, name string) (netip.Addr, error) {
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", name)
	if err != nil {
		return netip.Addr{}, err
	}
	for _, a := range addrs {
		if a = a.Unmap(); a.Is4() {
			return a, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("%s : aucune adresse IPv4", name)
}
