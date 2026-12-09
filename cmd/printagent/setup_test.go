package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/printhub-app/printagent/internal/config"
	"github.com/printhub-app/printagent/internal/upload"
)

// fakeSystem records what the wizard asks of the system.
type fakeSystem struct {
	installed  bool
	cfg        config.Config
	token      string
	goodToken  string
	reachable  bool
	checked    []platform
	installs   []config.Config
	installSec []secrets
	saves      []config.Config
	changes    []map[string]string
	updated    bool
	removed    bool
	// log is what the service writes after a start, handed out one line per second.
	log   []string
	clock time.Time
	// enterAt is the second of the wait when Enter is pressed; 0: never.
	enterAt int
	waits   int
	// progress is what the service would say of its round, at each wait.
	progress []progressState
}

func (f *fakeSystem) ops() setupOps {
	return setupOps{
		installed: func() (bool, error) { return f.installed, nil },
		status:    func() (string, error) { return "en marche, démarrage automatique", nil },
		load:      func() (config.Config, error) { return f.cfg, nil },
		token:     func() string { return f.token },
		install: func(cfg config.Config, sec secrets) (string, error) {
			f.installs, f.installSec = append(f.installs, cfg), append(f.installSec, sec)
			return "Service printagent installé et démarré.\n", nil
		},
		save: func(cfg config.Config, changes map[string]string) (bool, error) {
			if err := cfg.Validate(); err != nil {
				return false, err
			}
			f.saves, f.changes = append(f.saves, cfg), append(f.changes, changes)
			f.cfg = cfg
			if t, ok := changes[config.TokenFile]; ok {
				f.token = t
			}
			return true, nil
		},
		update:    func() error { f.updated = true; return nil },
		uninstall: func() error { f.removed = true; return nil },
		check: func(p platform) error {
			f.checked = append(f.checked, p)
			if !f.reachable {
				return errors.New("plateforme injoignable : dial tcp: connection refused")
			}
			if p.token != f.goodToken {
				return upload.ErrUnauthorized
			}
			return nil
		},
		localNets:        func() []string { return []string{"192.0.2.0/24"} },
		installedVersion: func() string { return "0.3.3" },
		runsInstalled:    func() bool { return false },
		logSize:          func() int64 { return 0 },
		readLog: func(offset int64) ([]string, int64, error) {
			if int(offset) >= len(f.log) {
				return nil, offset, nil
			}
			return f.log[offset : offset+1], offset + 1, nil
		},
		now: func() time.Time { return f.clock },
		readProgress: func() (progressState, bool) {
			if f.waits >= len(f.progress) {
				return progressState{}, false
			}
			st := f.progress[f.waits]
			st.At = f.clock
			return st, true
		},
		wait: func(d time.Duration) bool {
			f.clock = f.clock.Add(d)
			f.waits++
			return f.enterAt > 0 && f.waits >= f.enterAt
		},
	}
}

// newTestWizard answers the questions with lines, and the hidden questions with secrets.
func newTestWizard(f *fakeSystem, lines []string, secretAnswers []string) (*wizard, *strings.Builder) {
	out := &strings.Builder{}
	w := &wizard{
		in:      newLineReader(strings.NewReader(strings.Join(lines, "\n") + "\n")),
		out:     out,
		ops:     f.ops(),
		cfgPath: filepath.Join("conf", "config.json"),
	}
	w.readSecret = func() (string, error) {
		if len(secretAnswers) == 0 {
			return "", io.EOF
		}
		s := secretAnswers[0]
		secretAnswers = secretAnswers[1:]
		return s, nil
	}
	return w, out
}

func TestWizardInstall(t *testing.T) {
	f := &fakeSystem{goodToken: "bon-jeton", reachable: true}
	w, out := newTestWizard(f, []string{
		"printhub.exemple.fr",           // the address of the examples, refused
		"printhub.test-agent.fr/",       // https:// added, the slash removed
		"192.0.2.0/24, 198.51.100.7 x/", // a range that does not parse
		"192.0.2.0/24, 198.51.100.7",
		"", // community: public
		"", // install: yes
	}, []string{"jeton-revoque", "bon-jeton"})
	if err := w.run(); err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if len(f.installs) != 1 {
		t.Fatalf("install called %d times\n%s", len(f.installs), out)
	}
	cfg, sec := f.installs[0], f.installSec[0]
	if cfg.Server != "https://printhub.test-agent.fr" || sec.token != "bon-jeton" {
		t.Errorf("server %q, token %q", cfg.Server, sec.token)
	}
	if !slices.Equal(cfg.Targets, []string{"192.0.2.0/24", "198.51.100.7"}) || cfg.SNMP.Community != "public" {
		t.Errorf("targets %q, community %q", cfg.Targets, cfg.SNMP.Community)
	}
	if len(f.checked) != 2 {
		t.Errorf("the refused token should be asked again and tried: %d checks", len(f.checked))
	}
	for _, want := range []string{"adresse d'exemple", "Jeton reçu (9 caractère(s))", "jeton est refusé", "Connexion réussie"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q\n%s", want, out)
		}
	}
	if strings.Contains(out.String(), "bon-jeton") {
		t.Error("the token must never be shown")
	}
}

func TestWizardInstallUnreachable(t *testing.T) {
	f := &fakeSystem{goodToken: "bon-jeton"}
	w, out := newTestWizard(f, []string{
		"https://printhub.test-agent.fr",
		"1", // try again
		"5", // go on without
		"",  // local network
		"interne",
		"o",
	}, []string{"bon-jeton"})
	if err := w.run(); err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if len(f.checked) != 2 || len(f.installs) != 1 {
		t.Fatalf("checks %d, installs %d\n%s", len(f.checked), len(f.installs), out)
	}
	if cfg := f.installs[0]; len(cfg.Targets) != 0 || cfg.SNMP.Community != "interne" {
		t.Errorf("targets %q, community %q", cfg.Targets, cfg.SNMP.Community)
	}
}

func TestWizardInstallHTTPAndCancel(t *testing.T) {
	f := &fakeSystem{goodToken: "bon-jeton", reachable: true}
	w, out := newTestWizard(f, []string{
		"http://192.0.2.50:8787",
		"o", // accept http on a test network
		"",
		"",
		"n", // do not install
	}, []string{"bon-jeton"})
	if err := w.run(); err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if len(f.installs) != 0 || !strings.Contains(out.String(), "Installation annulée") {
		t.Errorf("a refused summary should install nothing\n%s", out)
	}
	if len(f.checked) != 1 || !f.checked[0].allowHTTP {
		t.Errorf("http should be allowed once accepted: %+v", f.checked)
	}
}

func TestWizardAborted(t *testing.T) {
	f := &fakeSystem{goodToken: "bon-jeton", reachable: true}
	w, _ := newTestWizard(f, []string{"https://printhub.test-agent.fr"}, []string{"bon-jeton"})
	w.in = newLineReader(strings.NewReader("https://printhub.test-agent.fr\n"))
	if err := w.run(); !errors.Is(err, errAborted) || len(f.installs) != 0 {
		t.Errorf("closed input: err %v, installs %d", err, len(f.installs))
	}
}

func TestWizardManage(t *testing.T) {
	cfg := config.Default()
	cfg.Server = "https://printhub.exemple.fr"
	f := &fakeSystem{installed: true, cfg: cfg, token: "bon-jeton", goodToken: "bon-jeton", reachable: true}
	w, out := newTestWizard(f, []string{
		"1", "printhub.test-agent.fr", // new address, the token kept (hidden Enter)
		"3", "10.0.5.0/24",
		"3", "local",
		"5", // update
		"",  // quit
	}, []string{""})
	if err := w.run(); err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if len(f.saves) != 3 {
		t.Fatalf("saves: %d\n%s", len(f.saves), out)
	}
	if f.saves[0].Server != "https://printhub.test-agent.fr" || len(f.changes[0]) != 0 {
		t.Errorf("first save: server %q, secret changes %v", f.saves[0].Server, f.changes[0])
	}
	if len(f.checked) != 1 || f.checked[0].token != "bon-jeton" {
		t.Errorf("the kept token should be tried at the new address: %+v", f.checked)
	}
	if !slices.Equal(f.saves[1].Targets, []string{"10.0.5.0/24"}) || len(f.saves[2].Targets) != 0 {
		t.Errorf("targets: %q then %q", f.saves[1].Targets, f.saves[2].Targets)
	}
	if !f.updated || f.removed {
		t.Errorf("updated %v, removed %v", f.updated, f.removed)
	}
	if !strings.Contains(out.String(), "Version installée : 0.3.3") {
		t.Errorf("the installed version should be shown\n%s", out)
	}
}

func TestWizardManageToken(t *testing.T) {
	cfg := config.Default()
	cfg.Server = "https://printhub.test-agent.fr"
	f := &fakeSystem{installed: true, cfg: cfg, token: "ancien", goodToken: "nouveau", reachable: true}
	w, out := newTestWizard(f, []string{"2", "6", "o"}, []string{"nouveau"})
	if err := w.run(); err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if len(f.changes) != 1 || f.changes[0][config.TokenFile] != "nouveau" {
		t.Errorf("token change: %v", f.changes)
	}
	if !f.removed {
		t.Errorf("uninstall should end the wizard\n%s", out)
	}
}

func TestNormalizeServer(t *testing.T) {
	ok := map[string]string{
		"printhub.test-agent.fr":           "https://printhub.test-agent.fr",
		" https://printhub.test-agent.fr/": "https://printhub.test-agent.fr",
		"http://192.0.2.50:8787":           "http://192.0.2.50:8787",
	}
	for in, want := range ok {
		if got, err := normalizeServer(in); err != nil || got != want {
			t.Errorf("normalizeServer(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"https://printhub.exemple.fr", "exemple.fr", "https://", "print hub.fr"} {
		if _, err := normalizeServer(in); err == nil {
			t.Errorf("normalizeServer(%q) should be refused", in)
		}
	}
}

func TestConfigureOpts(t *testing.T) {
	cur := config.Default()
	cur.Server, cur.Targets, cur.Exclude = "https://printhub.test-agent.fr", []string{"192.0.2.0/24"}, []string{"192.0.2.9"}
	cur.SNMP.Community, cur.ReadInterval = "interne", config.Duration(30*60e9)

	apply := func(args ...string) (config.Config, error) {
		o := newConfigureOpts(cur)
		specs := parseArgs(o.flags, args)
		return o.config(cur, specs)
	}
	cfg, err := apply("-server", "https://printhub.autre-test.fr")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "https://printhub.autre-test.fr" || cfg.SNMP.Community != "interne" ||
		!slices.Equal(cfg.Targets, cur.Targets) || !slices.Equal(cfg.Exclude, cur.Exclude) || cfg.ReadInterval != cur.ReadInterval {
		t.Errorf("only the server should change: %+v", cfg)
	}
	if cfg, err = apply("198.51.100.0/24", "-exclude", ""); err != nil || !slices.Equal(cfg.Targets, []string{"198.51.100.0/24"}) || len(cfg.Exclude) != 0 {
		t.Errorf("targets replaced, exclude cleared: %+v %v", cfg, err)
	}
	if cfg, err = apply("-local"); err != nil || len(cfg.Targets) != 0 {
		t.Errorf("-local: %+v %v", cfg, err)
	}
	if _, err = apply("-local", "198.51.100.0/24"); err == nil {
		t.Error("-local with ranges should be refused")
	}
	if _, err = apply("-server", "http://192.0.2.50"); err == nil {
		t.Error("plain http should be refused without -allow-http")
	}
	if got := cfgPathIn([]string{"10.0.0.0/24", "-community", "x", "-config", "/tmp/printagent/c.json"}); got != "/tmp/printagent/c.json" {
		t.Errorf("cfgPathIn = %q", got)
	}
}

func TestWizardFollow(t *testing.T) {
	cases := []struct {
		log  []string
		want string
	}{
		{[]string{
			"2026-12-09 15:00:00 printagent 0.3.4 démarré. Cibles : réseau local.",
			"2026-12-09 15:00:01 Recherche des imprimantes sur 254 adresse(s).",
			"2026-12-09 15:00:20 Recherche terminée : 12 imprimante(s).",
			"2026-12-09 15:00:40 Relevé de 12 imprimante(s).",
			"2026-12-09 15:00:41 Envoyé à la plateforme : 12 relevé(s), 12 accepté(s), 0 refusé(s).",
		}, "Tout fonctionne : les relevés sont arrivés"},
		{[]string{"2026-12-09 15:00:20 Recherche terminée : 0 imprimante(s)."}, "Aucune imprimante n'a répondu"},
		{[]string{"2026-12-09 15:00:00 Arrêt sur erreur : jeton refusé"}, "s'est arrêté sur cette erreur"},
		{[]string{"2026-12-09 15:00:41 Envoi : plateforme injoignable. 12 relevé(s) en attente sur le disque."}, "pas encore envoyés"},
		{nil, "pas encore fini"},
	}
	for _, c := range cases {
		f := &fakeSystem{log: c.log}
		w, out := newTestWizard(f, nil, nil)
		w.follow(0, true, true)
		if !strings.Contains(out.String(), c.want) {
			t.Errorf("log %q: output lacks %q\n%s", c.log, c.want, out)
		}
		if strings.Contains(out.String(), "2026-12-09") {
			t.Errorf("the time of the log lines should be left out\n%s", out)
		}
	}
}

func TestReadLogFrom(t *testing.T) {
	path := filepath.Join(t.TempDir(), "printagent.log")
	if err := os.WriteFile(path, []byte("un\ndeux\ntro"), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, off, err := readLogFrom(path, 0)
	if err != nil || !slices.Equal(lines, []string{"un", "deux"}) || off != 8 {
		t.Fatalf("first read: %q %d %v", lines, off, err)
	}
	os.WriteFile(path, []byte("un\ndeux\ntrois\n"), 0o600)
	if lines, off, _ = readLogFrom(path, off); !slices.Equal(lines, []string{"trois"}) || off != 14 {
		t.Errorf("next read: %q %d", lines, off)
	}
	os.WriteFile(path, []byte("neuf\n"), 0o600)
	if lines, _, _ = readLogFrom(path, off); !slices.Equal(lines, []string{"neuf"}) {
		t.Errorf("after a rotation: %q", lines)
	}
}

func TestExplainNetError(t *testing.T) {
	dns := fmt.Errorf("plateforme injoignable : %w", &net.DNSError{Err: "no such host", Name: "x"})
	if !strings.Contains(explainNetError(dns), "introuvable") {
		t.Error("a DNS error should point at the address")
	}
	if !strings.Contains(explainNetError(fmt.Errorf("x : %w", context.DeadlineExceeded)), "pare-feu") {
		t.Error("a timeout should point at the firewall")
	}
	if explainNetError(errors.New("plateforme : réponse HTTP 500")) != "" {
		t.Error("an HTTP error needs no network hint")
	}
}

func TestWizardFollowRestart(t *testing.T) {
	f := &fakeSystem{log: []string{
		"2026-12-09 15:00:00 printagent arrêté.",
		"2026-12-09 15:00:01 printagent 0.3.5 démarré.",
		"2026-12-09 15:00:01 12 imprimante(s) connue(s) depuis la recherche du 09/12/2026 à 14:00, prochaine recherche le 09/12/2026 à 18:00.",
		"2026-12-09 15:00:20 Relevé de 12 imprimante(s).",
		"2026-12-09 15:00:21 Envoyé à la plateforme : 12 relevé(s), 12 accepté(s), 0 refusé(s).",
	}}
	w, out := newTestWizard(f, nil, nil)
	w.follow(0, true, false)
	if !strings.Contains(out.String(), "l'agent a redémarré et ses relevés sont arrivés") || strings.Contains(out.String(), "arrêté.") {
		t.Errorf("restart:\n%s", out)
	}

	f = &fakeSystem{log: []string{"2026-12-09 15:00:01 Recherche des imprimantes sur 510 adresse(s)."}, enterAt: 3}
	w, out = newTestWizard(f, nil, nil)
	w.follow(0, true, false)
	if !strings.Contains(out.String(), "Suivi arrêté") || f.waits != 3 {
		t.Errorf("Enter should stop the wait at once (%d waits):\n%s", f.waits, out)
	}
}

func TestLineReader(t *testing.T) {
	pr, pw := io.Pipe()
	r := newLineReader(pr)
	if r.Enter(10 * time.Millisecond) {
		t.Fatal("nothing typed yet")
	}
	go pw.Write([]byte("5\n"))
	// The line typed after a wait goes to the next question, not lost.
	if s, err := r.Line(); err != nil || s != "5\n" {
		t.Errorf("Line = %q, %v", s, err)
	}
	go pw.Write([]byte("\n"))
	if !r.Enter(time.Second) {
		t.Error("Enter should be seen")
	}
	pw.Close()
}

func TestWizardFollowProgress(t *testing.T) {
	f := &fakeSystem{
		progress: []progressState{
			{Phase: "discover", Pass: 1, Done: 255, Total: 510, Printers: 7},
			{Phase: "discover", Pass: 2, Done: 100, Total: 480, Printers: 9},
		},
		log:     []string{"", "", "2026-12-09 15:00:20 Recherche terminée : 9 imprimante(s)."},
		enterAt: 4,
	}
	w, out := newTestWizard(f, nil, nil)
	w.follow(0, true, true)
	o := out.String()
	for _, want := range []string{"fermer cette fenêtre à tout moment", "Recherche [##########..........]  50 %  255/510 adresses, 7 imprimante(s)",
		"2e essai", "\r  Recherche terminée : 9 imprimante(s)."} {
		if !strings.Contains(o, want) {
			t.Errorf("output lacks %q\n%q", want, o)
		}
	}
}
