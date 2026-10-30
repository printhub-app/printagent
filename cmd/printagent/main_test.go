package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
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
