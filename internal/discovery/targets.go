package discovery

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

var ErrTooMany = errors.New("trop d'adresses")

// Expand turns IPv4 addresses and CIDR ranges into a list of host addresses, refusing to go
// beyond max so that a typo such as /16 instead of /24 cannot launch a huge scan.
func Expand(specs []string, max int) ([]netip.Addr, error) {
	var out []netip.Addr
	seen := map[netip.Addr]bool{}
	add := func(a netip.Addr) error {
		if seen[a] {
			return nil
		}
		if len(out) >= max {
			return fmt.Errorf("%w : plus de %d", ErrTooMany, max)
		}
		seen[a] = true
		out = append(out, a)
		return nil
	}
	for _, s := range specs {
		s = strings.TrimSpace(s)
		if !strings.Contains(s, "/") {
			a, err := netip.ParseAddr(s)
			if err != nil || !a.Is4() {
				return nil, fmt.Errorf("adresse IPv4 invalide : %q", s)
			}
			if err := add(a); err != nil {
				return nil, err
			}
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil || !p.Addr().Is4() {
			return nil, fmt.Errorf("plage IPv4 invalide : %q", s)
		}
		p = p.Masked()
		size := 1 << (32 - p.Bits())
		if size-2 > max {
			return nil, fmt.Errorf("%w : %s compte %d adresses (limite %d, option -max-hosts)", ErrTooMany, s, size, max)
		}
		a := p.Addr()
		for i := 0; i < size; i, a = i+1, a.Next() {
			if p.Bits() <= 30 && (i == 0 || i == size-1) {
				continue
			}
			if err := add(a); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
