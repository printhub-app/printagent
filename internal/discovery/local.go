package discovery

import (
	"fmt"
	"net"
	"net/netip"
)

type LocalNetwork struct {
	Prefix netip.Prefix
	Note   string
}

// LocalNetworks lists the IPv4 networks of the machine's active interfaces, used as the default
// scan range when none is given.
func LocalNetworks(max int) ([]LocalNetwork, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var found []netip.Prefix
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP.To4())
			if !ok {
				continue
			}
			ones, _ := ipn.Mask.Size()
			found = append(found, netip.PrefixFrom(ip, ones))
		}
	}
	return localNetworks(found, max), nil
}

// localNetworks keeps one entry per network and narrows a network larger than max to the /24
// around the machine, the usual place for printers on big flat networks.
func localNetworks(ifaceAddrs []netip.Prefix, max int) []LocalNetwork {
	var out []LocalNetwork
	seen := map[netip.Prefix]bool{}
	for _, p := range ifaceAddrs {
		a := p.Addr()
		if !a.Is4() || a.IsLoopback() || a.IsLinkLocalUnicast() || p.Bits() >= 31 {
			continue
		}
		n := LocalNetwork{Prefix: p.Masked()}
		if size := 1 << (32 - p.Bits()); size-2 > max {
			n.Prefix = netip.PrefixFrom(a, 24).Masked()
			n.Note = fmt.Sprintf("réseau /%d trop large, limité au /24 de cette machine", p.Bits())
		}
		if !seen[n.Prefix] {
			seen[n.Prefix] = true
			out = append(out, n)
		}
	}
	return out
}
