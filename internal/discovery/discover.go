package discovery

import (
	"context"
	"log"
	"net/netip"
	"sort"
	"sync"
	"time"
)

type Result struct {
	Address  string `json:"address"`
	Printer  bool   `json:"printer"`
	SysName  string `json:"sysName,omitempty"`
	SysDescr string `json:"sysDescr,omitempty"`
}

type Prober func(ctx context.Context, addr string) (Result, bool)

// A printer in sleep mode can answer its first request later than the probe timeout, and that
// request wakes it up. So the addresses that stayed silent are probed once more, at least
// wakeDelay after the first round started, when such a printer answers at once. Seen on site: two
// HP missed by a scan answered a direct read two minutes later.
var wakeDelay = 10 * time.Second

// Discover probes every address with at most concurrency probes in flight and at most rate
// probes started per second, probes the silent ones a second time, then returns the devices that
// answered, sorted by address.
func Discover(ctx context.Context, addrs []netip.Addr, concurrency, rate int, probe Prober) []Result {
	start := time.Now()
	out, silent := probeAll(ctx, addrs, concurrency, rate, probe)
	if len(silent) > 0 && ctx.Err() == nil {
		select {
		case <-time.After(time.Until(start.Add(wakeDelay))):
			again, _ := probeAll(ctx, silent, concurrency, rate, probe)
			out = append(out, again...)
		case <-ctx.Done():
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ai, _ := netip.ParseAddr(out[i].Address)
		aj, _ := netip.ParseAddr(out[j].Address)
		return ai.Less(aj)
	})
	return out
}

// probeAll returns the devices that answered and, in address order, the addresses that did not.
func probeAll(ctx context.Context, addrs []netip.Addr, concurrency, rate int, probe Prober) ([]Result, []netip.Addr) {
	if concurrency < 1 {
		concurrency = 1
	}
	var tick <-chan time.Time
	if rate > 0 {
		t := time.NewTicker(time.Second / time.Duration(rate))
		defer t.Stop()
		tick = t.C
	}
	sem := make(chan struct{}, concurrency)
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		out    []Result
		silent []netip.Addr
	)
loop:
	for _, a := range addrs {
		if tick != nil {
			select {
			case <-tick:
			case <-ctx.Done():
				break loop
			}
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break loop
		}
		wg.Add(1)
		go func(a netip.Addr) {
			defer wg.Done()
			defer func() { <-sem }()
			answered := false
			defer func() {
				if !answered {
					mu.Lock()
					silent = append(silent, a)
					mu.Unlock()
				}
			}()
			// One device with a broken SNMP stack must not bring the whole scan down.
			defer func() {
				if r := recover(); r != nil {
					log.Printf("probe %s: %v", a, r)
				}
			}()
			if r, ok := probe(ctx, a.String()); ok {
				answered = true
				mu.Lock()
				out = append(out, r)
				mu.Unlock()
			}
		}(a)
	}
	wg.Wait()
	sort.Slice(silent, func(i, j int) bool { return silent[i].Less(silent[j]) })
	return out, silent
}
