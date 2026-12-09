package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/printhub-app/printagent/internal/discovery"
	"github.com/printhub-app/printagent/internal/printer"
	"github.com/printhub-app/printagent/internal/store"
	"github.com/printhub-app/printagent/internal/upload"
)

// world is a fake network and clock: the clock moves only when the agent sleeps.
type world struct {
	t         *testing.T
	now       time.Time
	start     time.Time
	sleeps    int
	stopAfter int
	cancel    context.CancelFunc

	local     func(call int) ([]netip.Prefix, error)
	localCall int
	lookups   map[string][]string // answers per name, in order; "" fails; the last one repeats
	asleep    func(addr string, hour int) bool
	discover  []string         // "<hour>h <addresses>"
	reads     map[int][]string // hour -> addresses read
	sent      int
	sendErr   error
	logs      []string
}

func (w *world) hour() int { return int(w.now.Sub(w.start) / time.Hour) }

func (w *world) isAsleep(addr string) bool { return w.asleep != nil && w.asleep(addr, w.hour()) }

func (w *world) funcs() Funcs {
	return Funcs{
		Local: func() ([]netip.Prefix, error) {
			w.localCall++
			return w.local(w.localCall)
		},
		Lookup: func(_ context.Context, name string) (netip.Addr, error) {
			answers := w.lookups[name]
			a := answers[0]
			if len(answers) > 1 {
				w.lookups[name] = answers[1:]
			}
			if a == "" {
				return netip.Addr{}, errors.New("no such host")
			}
			return netip.MustParseAddr(a), nil
		},
		Discover: func(_ context.Context, addrs []netip.Addr) []discovery.Result {
			var list []string
			var out []discovery.Result
			for _, a := range addrs {
				list = append(list, a.String())
				if w.isAsleep(a.String()) {
					continue
				}
				// 10.0.0.2 answers SNMP but is not a printer.
				out = append(out, discovery.Result{Address: a.String(), Printer: a.String() != "10.0.0.2"})
			}
			w.discover = append(w.discover, fmt.Sprintf("%dh %s", w.hour(), strings.Join(list, " ")))
			return out
		},
		Read: func(_ context.Context, addr string) printer.Reading {
			w.reads[w.hour()] = append(w.reads[w.hour()], addr)
			return printer.Reading{Address: addr, CollectedAt: w.now, Reachable: !w.isAsleep(addr), Counters: []printer.Counter{}, Supplies: []printer.Supply{}}
		},
		Send: func(_ context.Context, rs []printer.Reading) (int, error) {
			if w.sendErr != nil {
				return 0, w.sendErr
			}
			w.sent += len(rs)
			return len(rs), nil
		},
		Now: func() time.Time { return w.now },
		Sleep: func(ctx context.Context, d time.Duration) error {
			w.now = w.now.Add(d)
			if w.sleeps++; w.sleeps >= w.stopAfter {
				w.cancel()
				return ctx.Err()
			}
			return nil
		},
		Logf: func(format string, args ...any) { w.logs = append(w.logs, fmt.Sprintf(format, args...)) },
	}
}

func newWorld(t *testing.T, stopAfter int) (*world, context.Context) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	start := time.Date(2026, 11, 2, 8, 0, 0, 0, time.Local)
	return &world{t: t, now: start, start: start, stopAfter: stopAfter, cancel: cancel, reads: map[int][]string{}}, ctx
}

func TestCadencesAndHostNames(t *testing.T) {
	w, ctx := newWorld(t, 9)
	// The copier moves to another address at the fourth lookup (DHCP), and its name cannot be
	// resolved once.
	w.lookups = map[string][]string{"copieur.exemple.local": {"10.0.0.50", "10.0.0.50", "10.0.0.50", "10.0.0.51", "", "10.0.0.51"}}
	targets, _ := discovery.Parse([]string{"10.0.0.1", "10.0.0.2", "10.0.0.9", "copieur.exemple.local"}, 100)
	exclude, _ := discovery.ParseExclude([]string{"10.0.0.9"})
	archive := t.TempDir()
	queue, _ := store.OpenQueue(t.TempDir(), 1000, 1<<30)
	s := Settings{Targets: targets, Exclude: exclude, MaxHosts: 100, ReadInterval: time.Hour, DiscoverInterval: 4 * time.Hour,
		ArchiveDir: archive, ArchiveDays: 30, Queue: queue}

	if err := Run(ctx, s, w.funcs()); err != nil {
		t.Fatal(err)
	}
	want := []string{"0h 10.0.0.1 10.0.0.2 10.0.0.50", "4h 10.0.0.1 10.0.0.2 10.0.0.51", "8h 10.0.0.1 10.0.0.2 10.0.0.51"}
	if !slices.Equal(w.discover, want) {
		t.Errorf("discoveries = %q, want %q", w.discover, want)
	}
	if len(w.reads) != 9 {
		t.Errorf("one reading per hour from 0h to 8h expected, got %v", w.reads)
	}
	for hour, want := range map[int]string{0: "10.0.0.1 10.0.0.50", 1: "10.0.0.1 10.0.0.50", 2: "10.0.0.1 10.0.0.51", 3: "10.0.0.1", 5: "10.0.0.1 10.0.0.51"} {
		if got := strings.Join(w.reads[hour], " "); got != want {
			t.Errorf("read at %dh = %q, want %q", hour, got, want)
		}
	}
	logs := strings.Join(w.logs, "\n")
	for _, want := range []string{"copieur.exemple.local : nouvelle adresse 10.0.0.51 (avant 10.0.0.50)", "imprimante non relevée cette fois"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log should say %q:\n%s", want, logs)
		}
	}
	if w.sent != 17 {
		t.Errorf("every reading should reach the platform: %d sent, want 17", w.sent)
	}
	if files, _ := os.ReadDir(archive); len(files) != 9 {
		t.Errorf("one archive file per round expected, got %d", len(files))
	}
}

func TestPrinterSilentAtDiscoveryStaysRead(t *testing.T) {
	defer func(d time.Duration) { keepSilent = d }(keepSilent)
	keepSilent = 6 * time.Hour
	w, ctx := newWorld(t, 13)
	// 10.0.0.3 sleeps through the discovery of 4h and wakes up at 6h; 10.0.0.4 is gone after 0h.
	w.asleep = func(addr string, hour int) bool {
		return addr == "10.0.0.3" && hour >= 4 && hour < 6 || addr == "10.0.0.4" && hour >= 1
	}
	targets, _ := discovery.Parse([]string{"10.0.0.1", "10.0.0.3", "10.0.0.4"}, 100)
	s := Settings{Targets: targets, MaxHosts: 100, ReadInterval: time.Hour, DiscoverInterval: 4 * time.Hour}
	if err := Run(ctx, s, w.funcs()); err != nil {
		t.Fatal(err)
	}
	for hour, want := range map[int]string{
		3:  "10.0.0.1 10.0.0.3 10.0.0.4",
		4:  "10.0.0.1 10.0.0.3 10.0.0.4", // silent at the discovery of 4h, but answered within keepSilent
		7:  "10.0.0.1 10.0.0.3 10.0.0.4",
		8:  "10.0.0.1 10.0.0.3", // 10.0.0.4 has not answered for 8 hours
		12: "10.0.0.1 10.0.0.3",
	} {
		if got := strings.Join(w.reads[hour], " "); got != want {
			t.Errorf("read at %dh = %q, want %q", hour, got, want)
		}
	}
	logs := strings.Join(w.logs, "\n")
	for _, want := range []string{
		"Recherche terminée : 1 imprimante(s), et 2 déjà connue(s) sans réponse, gardée(s) dans les relevés.",
		"10.0.0.4 : aucune réponse depuis le 02/11/2026 08:00, imprimante retirée des relevés.",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log should say %q:\n%s", want, logs)
		}
	}
}

func TestRefusedTokenStops(t *testing.T) {
	w, ctx := newWorld(t, 5)
	w.sendErr = upload.ErrUnauthorized
	targets, _ := discovery.Parse([]string{"10.0.0.1"}, 100)
	queue, _ := store.OpenQueue(t.TempDir(), 1000, 1<<30)
	s := Settings{Targets: targets, MaxHosts: 100, ReadInterval: time.Hour, DiscoverInterval: 4 * time.Hour, Queue: queue}
	if err := Run(ctx, s, w.funcs()); !errors.Is(err, upload.ErrUnauthorized) {
		t.Fatalf("a refused token should stop the agent: %v", err)
	}
	if w.sleeps != 0 {
		t.Errorf("the agent should stop at the first refusal, not after %d rounds", w.sleeps)
	}
	if n, _ := queue.Len(); n != 1 {
		t.Errorf("the reading should stay in the queue, %d left", n)
	}
}

func TestLocalNetworkLateAfterBoot(t *testing.T) {
	w, ctx := newWorld(t, 3)
	w.local = func(call int) ([]netip.Prefix, error) {
		if call == 1 {
			return nil, errors.New("no address yet")
		}
		return []netip.Prefix{netip.MustParsePrefix("10.0.0.0/30")}, nil
	}
	s := Settings{MaxHosts: 100, ReadInterval: time.Hour, DiscoverInterval: 4 * time.Hour, ArchiveDir: t.TempDir(), ArchiveDays: 30}
	if err := Run(ctx, s, w.funcs()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.discover, []string{"1h 10.0.0.1 10.0.0.2"}) {
		t.Errorf("without a network at start, discovery should come back one reading later, not hours later: %q", w.discover)
	}
	if got := strings.Join(w.reads[1], " ") + "|" + strings.Join(w.reads[2], " "); got != "10.0.0.1|10.0.0.1" {
		t.Errorf("reads = %v", w.reads)
	}
}

func TestRestartReadsKnownPrinters(t *testing.T) {
	state := filepath.Join(t.TempDir(), "printers.json")
	targets, _ := discovery.Parse([]string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}, 100)
	s := Settings{Targets: targets, MaxHosts: 100, ReadInterval: time.Hour, DiscoverInterval: 4 * time.Hour,
		StateFile: state, StateKey: "a"}

	// First run: a discovery at 0h, readings at 0h and 1h.
	w, ctx := newWorld(t, 2)
	if err := Run(ctx, s, w.funcs()); err != nil {
		t.Fatal(err)
	}
	if len(w.discover) != 1 {
		t.Fatalf("first run: %q", w.discover)
	}

	// Restarted at 1h30 (an update): the known printers are read at once, and the next discovery
	// comes at 4h, as it would have without the restart.
	w2, ctx2 := newWorld(t, 4)
	w2.now = w.now.Add(30 * time.Minute)
	w2.start = w.start
	if err := Run(ctx2, s, w2.funcs()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"4h 10.0.0.1 10.0.0.2 10.0.0.3"}; !slices.Equal(w2.discover, want) {
		t.Errorf("discoveries after the restart = %q, want %q", w2.discover, want)
	}
	if got := strings.Join(w2.reads[2], " "); got != "10.0.0.1 10.0.0.3" {
		t.Errorf("read at once after the restart: %q (reads %v)", got, w2.reads)
	}
	if !strings.Contains(strings.Join(w2.logs, "\n"), "2 imprimante(s) connue(s)") {
		t.Errorf("the log should say the printers are known:\n%s", strings.Join(w2.logs, "\n"))
	}

	// Other settings (new ranges): a discovery at once.
	s.StateKey = "b"
	w3, ctx3 := newWorld(t, 1)
	w3.now, w3.start = w2.now, w.start
	startHour := w3.hour()
	if err := Run(ctx3, s, w3.funcs()); err != nil {
		t.Fatal(err)
	}
	if len(w3.discover) != 1 || !strings.HasPrefix(w3.discover[0], fmt.Sprintf("%dh ", startHour)) {
		t.Errorf("new settings should start with a discovery: %q", w3.discover)
	}
}
