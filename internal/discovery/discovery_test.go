package discovery

import (
	"context"
	"errors"
	"math"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	got, err := Parse([]string{"10.0.0.0/30", "10.0.0.9", "Imprimante-Accueil.exemple.local.", "10.0.0.1", "imprimante-accueil.exemple.local", "copieur2"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.0.0.1", "10.0.0.2", "10.0.0.9"}
	if len(got.Addrs) != len(want) {
		t.Fatalf("got %v, want %v", got.Addrs, want)
	}
	for i := range want {
		if got.Addrs[i].String() != want[i] {
			t.Errorf("address %d = %s, want %s", i, got.Addrs[i], want[i])
		}
	}
	if len(got.Names) != 2 || got.Names[0] != "imprimante-accueil.exemple.local" || got.Names[1] != "copieur2" {
		t.Errorf("names should be kept once, in lower case, without the final dot: %v", got.Names)
	}

	if one, _ := Parse([]string{"192.168.1.7/32"}, 10); len(one.Addrs) != 1 || one.Addrs[0].String() != "192.168.1.7" {
		t.Errorf("/32 should give the address itself, got %v", one.Addrs)
	}
	if _, err := Parse([]string{"10.0.0.0/16"}, 1024); !errors.Is(err, ErrTooMany) {
		t.Errorf("a /16 must be refused under the default limit, got %v", err)
	}
	bad := []string{"10.0.0.300", "fe80::1", "imprimante.local/24", "1234", "-copieur", "copieur-.local",
		"copieur_1.local", "a..b", "", "copieur 1", strings.Repeat("a", 64) + ".local"}
	for _, s := range bad {
		if _, err := Parse([]string{s}, 10); err == nil {
			t.Errorf("%q should be refused", s)
		}
	}
}

func TestExclude(t *testing.T) {
	ex, err := ParseExclude([]string{"10.0.0.8/29", "10.0.0.20"})
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]bool{"10.0.0.7": false, "10.0.0.8": true, "10.0.0.15": true, "10.0.0.20": true, "10.0.0.21": false} {
		if got := Excluded(netip.MustParseAddr(addr), ex); got != want {
			t.Errorf("Excluded(%s) = %v", addr, got)
		}
	}
	for _, s := range []string{"imprimante.local", "fe80::1", "10.0.0.300"} {
		if _, err := ParseExclude([]string{s}); err == nil {
			t.Errorf("exclusion %q should be refused", s)
		}
	}
}

func TestLocalNetworks(t *testing.T) {
	in := []netip.Prefix{
		netip.MustParsePrefix("192.168.0.42/24"),
		netip.MustParsePrefix("192.168.0.77/24"),
		netip.MustParsePrefix("10.20.30.40/16"),
		netip.MustParsePrefix("10.8.0.2/32"),
		netip.MustParsePrefix("169.254.3.4/16"),
		netip.MustParsePrefix("127.0.0.1/8"),
	}
	got := localNetworks(in, 1024)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Prefix.String() != "192.168.0.0/24" || got[0].Note != "" {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Prefix.String() != "10.20.30.0/24" || got[1].Note == "" {
		t.Errorf("a /16 should be narrowed to the machine's /24 with a note: %+v", got[1])
	}
}

func TestDiscover(t *testing.T) {
	defer func(d time.Duration) { wakeDelay = d }(wakeDelay)
	wakeDelay = 0
	targets, _ := Parse([]string{"10.0.0.0/28"}, 100)
	addrs := targets.Addrs
	var inFlight, peak int32
	probe := func(_ context.Context, addr string) (Result, bool) {
		n := atomic.AddInt32(&inFlight, 1)
		defer atomic.AddInt32(&inFlight, -1)
		for {
			p := atomic.LoadInt32(&peak)
			if n <= p || atomic.CompareAndSwapInt32(&peak, p, n) {
				break
			}
		}
		switch addr {
		case "10.0.0.5":
			panic("broken SNMP stack")
		case "10.0.0.12", "10.0.0.3":
			return Result{Address: addr, Printer: true}, true
		}
		return Result{}, false
	}
	got := Discover(context.Background(), addrs, 3, 0, probe)
	if len(got) != 2 || got[0].Address != "10.0.0.3" || got[1].Address != "10.0.0.12" {
		t.Errorf("got %+v", got)
	}
	if peak > 3 {
		t.Errorf("%d probes ran at once, limit is 3", peak)
	}
	_ = netip.Addr{}
}

func TestDiscoverWakesSleepingPrinters(t *testing.T) {
	defer func(d time.Duration) { wakeDelay = d }(wakeDelay)
	wakeDelay = 50 * time.Millisecond
	targets, _ := Parse([]string{"10.0.0.0/29"}, 100)
	addrs := targets.Addrs
	var mu sync.Mutex
	probes := map[string][]time.Time{}
	probe := func(_ context.Context, addr string) (Result, bool) {
		mu.Lock()
		probes[addr] = append(probes[addr], time.Now())
		n := len(probes[addr])
		mu.Unlock()
		// 10.0.0.2 is awake, 10.0.0.4 is asleep and only answers once woken by the first probe.
		if addr == "10.0.0.2" || (addr == "10.0.0.4" && n > 1) {
			return Result{Address: addr, Printer: true}, true
		}
		return Result{}, false
	}
	start := time.Now()
	got := Discover(context.Background(), addrs, 4, 0, probe)
	if len(got) != 2 || got[0].Address != "10.0.0.2" || got[1].Address != "10.0.0.4" {
		t.Errorf("got %+v", got)
	}
	if n := len(probes["10.0.0.2"]); n != 1 {
		t.Errorf("an address that answered was probed %d times", n)
	}
	if n := len(probes["10.0.0.6"]); n != 2 {
		t.Errorf("a silent address was probed %d times, want 2", n)
	}
	if p := probes["10.0.0.4"]; len(p) != 2 || p[1].Sub(start) < wakeDelay {
		t.Errorf("the second probe must come at least %v after the start: %v", wakeDelay, p)
	}
}

// A /0 overflowed the int of a 32-bit ARM machine (Raspberry Pi) and gave no address at all, which
// the agent would then have taken for "the local network".
func TestParseRefusesHugeRanges(t *testing.T) {
	for _, s := range []string{"0.0.0.0/0", "0.0.0.0/1", "10.0.0.0/8"} {
		if _, err := Parse([]string{s}, 1024); !errors.Is(err, ErrTooMany) {
			t.Errorf("Parse(%s) = %v, want ErrTooMany", s, err)
		}
	}
	if got := hostCount(netip.MustParsePrefix("0.0.0.0/0")); got != math.MaxInt32 {
		t.Errorf("hostCount(/0) = %d", got)
	}
}

func TestDiscoverProgress(t *testing.T) {
	defer func(d time.Duration) { wakeDelay = d }(wakeDelay)
	wakeDelay = 0
	addrs := []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("192.0.2.3")}
	probe := func(_ context.Context, addr string) (Result, bool) {
		return Result{Address: addr, Printer: true}, addr == "192.0.2.2"
	}
	var calls [][4]int
	DiscoverProgress(context.Background(), addrs, 2, 0, probe, func(pass, done, total, printers int) {
		calls = append(calls, [4]int{pass, done, total, printers})
	})
	want := [][4]int{{1, 3, 3, 1}, {2, 2, 2, 1}}
	got := [][4]int{}
	for i, c := range calls {
		if i+1 == len(calls) || calls[i+1][0] != c[0] {
			got = append(got, c)
		}
	}
	if len(calls) != 5 || !slices.Equal(got, want) {
		t.Errorf("progress calls %v, last of each pass %v, want %v", calls, got, want)
	}
}
