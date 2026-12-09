package agent

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"time"

	"github.com/printhub-app/printagent/internal/store"
)

// The printers found are kept on disk, so that a restart (an update, a change of settings, a
// reboot) reads them at once instead of searching the whole network again: the next discovery
// then comes when it was due.

type savedPrinter struct {
	Addr string    `json:"addr"`
	Name string    `json:"name,omitempty"`
	Seen time.Time `json:"seen"`
}

type savedState struct {
	// Key names the settings the list was found with (targets, exclusions, SNMP). Another key: the
	// list is not used, and a discovery runs at once.
	Key          string         `json:"key"`
	DiscoveredAt time.Time      `json:"discoveredAt"`
	Printers     []savedPrinter `json:"printers"`
}

// loadState returns the saved list when it was found with the same settings and is still usable,
// with the time of its discovery.
func (r *runner) loadState(now time.Time) (time.Time, bool) {
	if r.s.StateFile == "" {
		return time.Time{}, false
	}
	data, err := os.ReadFile(r.s.StateFile)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			r.f.Logf("Imprimantes connues : %v", err)
		}
		return time.Time{}, false
	}
	var st savedState
	if err := json.Unmarshal(data, &st); err != nil || st.Key != r.s.StateKey || len(st.Printers) == 0 ||
		st.DiscoveredAt.After(now) || now.Sub(st.DiscoveredAt) >= keepSilent {
		return time.Time{}, false
	}
	var list []found
	for _, p := range st.Printers {
		a, err := netip.ParseAddr(p.Addr)
		if err != nil || now.Sub(p.Seen) >= keepSilent {
			continue
		}
		list = append(list, found{addr: a, name: p.Name, seen: p.Seen})
	}
	if len(list) == 0 {
		return time.Time{}, false
	}
	r.found, r.discoveredAt = list, st.DiscoveredAt
	return st.DiscoveredAt, true
}

func (r *runner) saveState() {
	if r.s.StateFile == "" || r.discoveredAt.IsZero() {
		return
	}
	st := savedState{Key: r.s.StateKey, DiscoveredAt: r.discoveredAt, Printers: make([]savedPrinter, len(r.found))}
	for i, p := range r.found {
		st.Printers[i] = savedPrinter{Addr: p.addr.String(), Name: p.name, Seen: p.seen}
	}
	if err := store.SaveJSON(r.s.StateFile, st); err != nil {
		r.f.Logf("Imprimantes connues : %v", err)
	}
}
