package discovery

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestExpand(t *testing.T) {
	got, err := Expand([]string{"10.0.0.0/30", "10.0.0.9", "10.0.0.1"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.0.0.1", "10.0.0.2", "10.0.0.9"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("address %d = %s, want %s", i, got[i], want[i])
		}
	}

	if one, _ := Expand([]string{"192.168.1.7/32"}, 10); len(one) != 1 || one[0].String() != "192.168.1.7" {
		t.Errorf("/32 should give the address itself, got %v", one)
	}
	if _, err := Expand([]string{"10.0.0.0/16"}, 1024); !errors.Is(err, ErrTooMany) {
		t.Errorf("a /16 must be refused under the default limit, got %v", err)
	}
	for _, bad := range []string{"10.0.0.300", "printer.local", "fe80::1"} {
		if _, err := Expand([]string{bad}, 10); err == nil {
			t.Errorf("%q should be refused", bad)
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
	addrs, _ := Expand([]string{"10.0.0.0/28"}, 100)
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
	addrs, _ := Expand([]string{"10.0.0.0/29"}, 100)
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
