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

// Discover probes every address with at most concurrency probes in flight and at most rate
// probes started per second, then returns the devices that answered, sorted by address.
func Discover(ctx context.Context, addrs []netip.Addr, concurrency, rate int, probe Prober) []Result {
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
		mu  sync.Mutex
		wg  sync.WaitGroup
		out []Result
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
			// One device with a broken SNMP stack must not bring the whole scan down.
			defer func() {
				if r := recover(); r != nil {
					log.Printf("probe %s: %v", a, r)
				}
			}()
			if r, ok := probe(ctx, a.String()); ok {
				mu.Lock()
				out = append(out, r)
				mu.Unlock()
			}
		}(a)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool {
		ai, _ := netip.ParseAddr(out[i].Address)
		aj, _ := netip.ParseAddr(out[j].Address)
		return ai.Less(aj)
	})
	return out
}
