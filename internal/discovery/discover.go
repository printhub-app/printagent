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
	return DiscoverProgress(ctx, addrs, concurrency, rate, probe, nil)
}

// Progress is told, after each probe, which pass runs (1, or 2 for the silent addresses probed
// again), how many of its addresses are done, out of how many, and how many printers answered so
// far.
type Progress func(pass, done, total, printers int)

// DiscoverProgress is Discover, telling its progress; progress may be nil.
func DiscoverProgress(ctx context.Context, addrs []netip.Addr, concurrency, rate int, probe Prober, progress Progress) []Result {
	start := time.Now()
	printers := 0
	report := func(pass int, total int) func(done int, r *Result) {
		return func(done int, r *Result) {
			if r != nil && r.Printer {
				printers++
			}
			if progress != nil {
				progress(pass, done, total, printers)
			}
		}
	}
	out, silent := probeAll(ctx, addrs, concurrency, rate, probe, report(1, len(addrs)))
	if len(silent) > 0 && ctx.Err() == nil {
		select {
		case <-time.After(time.Until(start.Add(wakeDelay))):
			again, _ := probeAll(ctx, silent, concurrency, rate, probe, report(2, len(silent)))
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
// done, when not nil, is called under the lock after each probe, with the count of probes done and
// the device that answered, if any.
func probeAll(ctx context.Context, addrs []netip.Addr, concurrency, rate int, probe Prober, done func(int, *Result)) ([]Result, []netip.Addr) {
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
		count  int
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
			var found *Result
			defer func() {
				mu.Lock()
				defer mu.Unlock()
				if !answered {
					silent = append(silent, a)
				}
				count++
				if done != nil {
					done(count, found)
				}
			}()
			// One device with a broken SNMP stack must not bring the whole scan down.
			defer func() {
				if r := recover(); r != nil {
					log.Printf("probe %s: %v", a, r)
				}
			}()
			if r, ok := probe(ctx, a.String()); ok {
				answered, found = true, &r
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
