// Package agent runs the agent unattended: it looks for printers on one cadence and reads them on
// another, keeps every round on disk, and sends the readings to the platform when there is one.
package agent

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/printhub-app/printagent/internal/discovery"
	"github.com/printhub-app/printagent/internal/printer"
	"github.com/printhub-app/printagent/internal/store"
	"github.com/printhub-app/printagent/internal/upload"
)

// Settings say what to query and how often.
type Settings struct {
	// Targets to query. With neither address nor name: the local networks of the machine, looked
	// up again at each discovery.
	Targets          discovery.Targets
	Exclude          []netip.Prefix
	MaxHosts         int
	ReadInterval     time.Duration
	DiscoverInterval time.Duration
	// ArchiveDir receives every round, kept ArchiveDays days. Empty: no archive.
	ArchiveDir  string
	ArchiveDays int
	// Queue keeps what the platform has not received. Nil without a platform.
	Queue *store.Queue
	// StateFile keeps the printers found between two runs; StateKey names the settings they were
	// found with. Empty: every run starts with a discovery.
	StateFile string
	StateKey  string
}

// Funcs are how the agent reaches the outside world; tests replace them. Now and Sleep default to
// the clock.
type Funcs struct {
	Local    func() ([]netip.Prefix, error)
	Lookup   func(ctx context.Context, name string) (netip.Addr, error)
	Discover func(ctx context.Context, addrs []netip.Addr) []discovery.Result
	Read     func(ctx context.Context, addr string) printer.Reading
	// Send posts readings to the platform and returns how many, from the start, went through.
	Send  func(ctx context.Context, readings []printer.Reading) (int, error)
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
	Logf  func(format string, args ...any)
	// Progress, when set, is told how many printers of the round are read, out of how many.
	Progress func(done, total int)
}

// found is a printer to read: the host name it was found under, if any, so that its address can
// follow the DNS between two discoveries, and the last time it answered.
type found struct {
	addr netip.Addr
	name string
	seen time.Time
}

func (p found) label() string {
	if p.name != "" {
		return p.name
	}
	return p.addr.String()
}

// keepSilent is how long a printer found once stays in the readings without answering. A printer
// asleep during a discovery (on a customer site, an HP M680 missed two discoveries in a row) is still read every
// hour instead of vanishing until the next discovery; one removed for good leaves after a week.
var keepSilent = 7 * 24 * time.Hour

type runner struct {
	s            Settings
	f            Funcs
	found        []found
	discoveredAt time.Time
}

// Run looks for printers at once and every DiscoverInterval, and reads them at once and every
// ReadInterval, until ctx is done. It returns early only when the platform refuses the token of
// the agent, which waiting will not fix.
func Run(ctx context.Context, s Settings, f Funcs) error {
	if f.Now == nil {
		f.Now = time.Now
	}
	if f.Sleep == nil {
		f.Sleep = sleep
	}
	r := &runner{s: s, f: f}
	nextDiscover, nextRead := f.Now(), f.Now()
	if at, ok := r.loadState(f.Now()); ok {
		// Read the known printers at once; search again when the discovery is due.
		if due := at.Add(s.DiscoverInterval); due.After(nextDiscover) {
			nextDiscover = due
		}
		f.Logf("%d imprimante(s) connue(s) depuis la recherche du %s, prochaine recherche le %s.",
			len(r.found), at.Format("02/01/2006 à 15:04"), nextDiscover.Format("02/01/2006 à 15:04"))
	}
	for {
		now := f.Now()
		if !now.Before(nextDiscover) {
			nextDiscover = now.Add(s.DiscoverInterval)
			if !r.discover(ctx, now) {
				// No network yet after a boot, or every printer off: look again at the next
				// reading rather than hours later.
				nextDiscover = now.Add(s.ReadInterval)
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if !now.Before(nextRead) {
			nextRead = now.Add(s.ReadInterval)
			if err := r.read(ctx, now); err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		next := nextRead
		if nextDiscover.Before(next) {
			next = nextDiscover
		}
		if wait := next.Sub(f.Now()); wait > 0 {
			if f.Sleep(ctx, wait) != nil {
				return nil
			}
		}
	}
}

// discover lists the printers that answer now, keeps the printers found before that answered within
// keepSilent, and tells whether any printer answered. A discovery stopped halfway keeps the previous
// list.
func (r *runner) discover(ctx context.Context, now time.Time) bool {
	t := r.s.Targets
	if len(t.Addrs) == 0 && len(t.Names) == 0 {
		nets, err := r.f.Local()
		if err != nil || len(nets) == 0 {
			r.f.Logf("Aucun réseau local détecté : recherche reportée.")
			return false
		}
		specs := make([]string, len(nets))
		for i, n := range nets {
			specs[i] = n.String()
		}
		if t, err = discovery.Parse(specs, r.s.MaxHosts); err != nil {
			r.f.Logf("Réseau local : %v", err)
			return false
		}
	}
	var addrs []netip.Addr
	seen := map[netip.Addr]bool{}
	add := func(a netip.Addr) {
		if !seen[a] && !discovery.Excluded(a, r.s.Exclude) {
			seen[a] = true
			addrs = append(addrs, a)
		}
	}
	for _, a := range t.Addrs {
		add(a)
	}
	names := map[netip.Addr]string{}
	for _, name := range t.Names {
		a, err := r.f.Lookup(ctx, name)
		if err != nil {
			r.f.Logf("%s : nom introuvable (%v).", name, err)
			continue
		}
		if _, dup := names[a]; !dup {
			names[a] = name
		}
		add(a)
	}
	r.f.Logf("Recherche des imprimantes sur %d adresse(s).", len(addrs))
	results := r.f.Discover(ctx, addrs)
	if ctx.Err() != nil {
		return true
	}
	var list []found
	answered := map[netip.Addr]bool{}
	for _, res := range results {
		if a, err := netip.ParseAddr(res.Address); err == nil && res.Printer {
			list = append(list, found{addr: a, name: names[a], seen: now})
			answered[a] = true
		}
	}
	n, kept := len(list), 0
	for _, p := range r.found {
		if answered[p.addr] || p.name != "" && slices.ContainsFunc(list[:n], func(q found) bool { return q.name == p.name }) {
			continue
		}
		if now.Sub(p.seen) >= keepSilent {
			r.f.Logf("%s : aucune réponse depuis le %s, imprimante retirée des relevés.", p.label(), p.seen.Format("02/01/2006 15:04"))
			continue
		}
		list = append(list, p)
		kept++
	}
	slices.SortFunc(list, func(a, b found) int { return a.addr.Compare(b.addr) })
	r.found, r.discoveredAt = list, now
	r.saveState()
	if kept > 0 {
		r.f.Logf("Recherche terminée : %d imprimante(s), et %d déjà connue(s) sans réponse, gardée(s) dans les relevés.", n, kept)
	} else {
		r.f.Logf("Recherche terminée : %d imprimante(s).", n)
	}
	return n > 0
}

// read reads the printers of the list, archives the round, then sends it with whatever still waits
// in the queue. A round stopped halfway is still kept, but not sent.
func (r *runner) read(ctx context.Context, at time.Time) error {
	var readings []printer.Reading
	seen := map[netip.Addr]bool{}
	for i := range r.found {
		if ctx.Err() != nil {
			break
		}
		p := &r.found[i]
		if p.name != "" {
			a, err := r.f.Lookup(ctx, p.name)
			if err != nil {
				r.f.Logf("%s : nom introuvable (%v), imprimante non relevée cette fois.", p.name, err)
				continue
			}
			if a != p.addr {
				r.f.Logf("%s : nouvelle adresse %s (avant %s).", p.name, a, p.addr)
				p.addr = a
			}
			if discovery.Excluded(a, r.s.Exclude) {
				continue
			}
		}
		if seen[p.addr] {
			continue
		}
		seen[p.addr] = true
		reading := r.f.Read(ctx, p.addr.String())
		if reading.Reachable {
			p.seen = at
		}
		readings = append(readings, reading)
		if r.f.Progress != nil {
			r.f.Progress(i+1, len(r.found))
		}
	}
	r.f.Logf("Relevé de %d imprimante(s).", len(readings))
	r.saveState()

	if r.s.ArchiveDir != "" {
		if len(readings) > 0 {
			if _, err := store.WriteArchive(r.s.ArchiveDir, at, readings); err != nil {
				r.f.Logf("Archive : %v", err)
			}
		}
		if _, err := store.PruneArchive(r.s.ArchiveDir, at, r.s.ArchiveDays); err != nil {
			r.f.Logf("Archive : %v", err)
		}
	}
	if r.s.Queue == nil || r.f.Send == nil {
		return nil
	}
	if dropped, err := r.s.Queue.Add(at, readings); err != nil {
		r.f.Logf("File d'attente : %v", err)
	} else if dropped > 0 {
		r.f.Logf("File d'attente pleine : %d relevé(s) parmi les plus anciens abandonné(s).", dropped)
	}
	if ctx.Err() != nil {
		return nil
	}
	_, err := r.s.Queue.Drain(ctx, r.f.Send)
	switch {
	case errors.Is(err, upload.ErrUnauthorized):
		return err
	case err != nil && ctx.Err() == nil:
		left, _ := r.s.Queue.Len()
		r.f.Logf("Envoi : %v. %d relevé(s) en attente sur le disque.", err, left)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
