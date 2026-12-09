package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/printhub-app/printagent/internal/config"
	"github.com/printhub-app/printagent/internal/upload"
)

func writeWalk(t *testing.T, path string, modified time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(".1.3.6.1.2.1.1.1.0 = STRING: \"Test printer\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func TestReadReplay(t *testing.T) {
	recorded := time.Date(2026, 10, 26, 14, 27, 52, 0, time.UTC)
	dir := filepath.Join(t.TempDir(), "192.0.2.10")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	walk := filepath.Join(dir, "walk.snmpwalk")
	writeWalk(t, walk, recorded)

	r, err := readReplay(walk, nil, true)
	if err != nil || r.Address != "192.0.2.10" || !r.CollectedAt.Equal(recorded) {
		t.Errorf("address from the folder: err=%v address=%q collectedAt=%v", err, r.Address, r.CollectedAt)
	}
	if r, err := readReplay(walk, []string{"192.0.2.20"}, true); err != nil || r.Address != "192.0.2.20" {
		t.Errorf("address given after the file: err=%v address=%q", err, r.Address)
	}
	if _, err := readReplay(walk, []string{"192.0.2.20", "192.0.2.21"}, false); err == nil {
		t.Error("two addresses for one replay should be refused")
	}

	loose := filepath.Join(t.TempDir(), "walk.snmpwalk")
	writeWalk(t, loose, recorded)
	if r, err := readReplay(loose, nil, false); err != nil || r.Address != "replay:walk.snmpwalk" {
		t.Errorf("printed without address: err=%v address=%q", err, r.Address)
	}
	if _, err := readReplay(loose, nil, true); err == nil {
		t.Error("a replay without the address of its printer should not be sent")
	}
}

func TestReadTarget(t *testing.T) {
	ctx := context.Background()
	if got, err := readTarget(ctx, "192.0.2.10"); err != nil || got != "192.0.2.10" {
		t.Errorf("an address is read as is: %q %v", got, err)
	}
	if got, err := readTarget(ctx, "localhost"); err != nil || got != "127.0.0.1" {
		t.Errorf("a name is read at its IPv4 address: %q %v", got, err)
	}
	for _, bad := range []string{"192.0.2.0/24", "fe80::1", "copieur_1"} {
		if _, err := readTarget(ctx, bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

func TestCheckV3Passwords(t *testing.T) {
	v3 := func(level string) config.SNMP { return config.SNMP{Version: "3", V3User: "agent", V3Level: level} }
	cases := []struct {
		snmp config.SNMP
		sec  secrets
		ok   bool
	}{
		{config.SNMP{Version: "2c"}, secrets{}, true},
		{v3("noAuthNoPriv"), secrets{}, true},
		{v3("authNoPriv"), secrets{}, false},
		{v3("authNoPriv"), secrets{v3Auth: "a"}, true},
		{v3("authPriv"), secrets{v3Auth: "a"}, false},
		{v3(""), secrets{v3Auth: "a", v3Priv: "p"}, true},
	}
	for i, c := range cases {
		if err := checkV3Passwords(c.snmp, c.sec); (err == nil) != c.ok {
			t.Errorf("case %d: %v", i, err)
		}
	}
}

func TestRunConfigured(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	ctx := context.Background()
	if err := runConfigured(ctx, path, dir); err == nil || !strings.Contains(err.Error(), "service install") {
		t.Errorf("a missing config should say how to create it: %v", err)
	}
	cfg := config.Default()
	cfg.ReadInterval = config.Duration(30 * time.Second)
	config.Save(path, cfg)
	if err := runConfigured(ctx, path, dir); err == nil || !strings.Contains(err.Error(), "readInterval") {
		t.Errorf("an invalid config should be refused and named: %v", err)
	}
	cfg = config.Default()
	cfg.Server = "https://printhub.exemple.fr"
	config.Save(path, cfg)
	if err := runConfigured(ctx, path, dir); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "token")) {
		t.Errorf("a missing token should name its file: %v", err)
	}
}

func TestReport(t *testing.T) {
	var out bytes.Buffer
	logOut = &out
	t.Cleanup(func() { logOut = os.Stderr })
	report(upload.Result{Sent: 3, Accepted: 2, Ignored: 1})
	report(upload.Result{Sent: 2, Accepted: 1, Rejected: 1, Errors: []upload.ItemError{{Index: 1, Message: "collectedAt : date dans le futur"}}})
	for _, want := range []string{
		" Envoyé à la plateforme : 3 relevé(s), 2 accepté(s), 0 refusé(s), 1 ignoré(s) (numéro de série sur liste noire).\n",
		" Envoyé à la plateforme : 2 relevé(s), 1 accepté(s), 1 refusé(s).\n",
		" relevé 2 refusé : collectedAt : date dans le futur\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the log should hold %q:\n%s", want, out.String())
		}
	}
}

func TestSNMPFlagsValidate(t *testing.T) {
	ok := snmpFlags{version: "2c", port: 161, timeout: time.Second, retries: 1}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]snmpFlags{
		"port 0":     {version: "2c", port: 0, timeout: time.Second},
		"port 70000": {version: "2c", port: 70000, timeout: time.Second},
		"timeout 0":  {version: "2c", port: 161},
		"retries -1": {version: "2c", port: 161, timeout: time.Second, retries: -1},
		"version 4":  {version: "4", port: 161, timeout: time.Second},
		"v3 no user": {version: "3", port: 161, timeout: time.Second},
	} {
		if err := f.validate(); err == nil {
			t.Errorf("%s should be refused", name)
		}
	}
}
