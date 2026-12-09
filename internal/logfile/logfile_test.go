package logfile

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "printagent.log")
	w, err := Open(path, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		fmt.Fprintf(w, "ligne %02d du journal de test\n", i) // 29 bytes: 3 lines per file
	}
	w.Close()

	for _, name := range []string{"printagent.log", "printagent.log.1", "printagent.log.2", "printagent.log.3"} {
		info, err := os.Stat(filepath.Join(filepath.Dir(path), name))
		if err != nil || info.Size() > 100 {
			t.Errorf("%s: %v (size %d, limit 100)", name, err, info.Size())
		}
	}
	if _, err := os.Stat(path + ".4"); !os.IsNotExist(err) {
		t.Error("only 3 old files should be kept")
	}
	current, _ := os.ReadFile(path)
	previous, _ := os.ReadFile(path + ".1")
	if !strings.HasSuffix(string(current), "ligne 19 du journal de test\n") || !strings.HasPrefix(string(previous), "ligne 15") {
		t.Errorf("the newest lines should be in the current file:\n%s\nthen in .1:\n%s", current, previous)
	}

	// Reopening appends.
	w, _ = Open(path, 100, 3)
	fmt.Fprint(w, "suite\n")
	w.Close()
	if data, _ := os.ReadFile(path); !strings.HasSuffix(string(data), "ligne 19 du journal de test\nsuite\n") {
		t.Errorf("reopening should append:\n%s", data)
	}
}

func TestByteOrderMarkOnNewFilesOnly(t *testing.T) {
	defer func(b bool) { writeBOM = b }(writeBOM)
	writeBOM = true
	path := filepath.Join(t.TempDir(), "printagent.log")
	w, err := Open(path, 1<<20, 2)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(w, "printagent démarré\n")
	w.Close()
	w, _ = Open(path, 1<<20, 2)
	fmt.Fprint(w, "suite\n")
	w.Close()

	data, _ := os.ReadFile(path)
	if want := "\uFEFFprintagent démarré\nsuite\n"; string(data) != want {
		t.Errorf("got %q, want %q: one mark at the start of a new file, none when appending", data, want)
	}
}

// A rotation that cannot open the new file must not end the log for good: the next line tries again.
func TestReopensAfterAFailedRotation(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the test cannot write to")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "printagent.log")
	w, err := Open(path, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	fmt.Fprint(w, "premiere ligne\n")
	os.Remove(path)
	os.Chmod(dir, 0o500)
	if _, err := fmt.Fprint(w, "perdue\n"); err == nil {
		t.Fatal("the rotation should have failed")
	}
	os.Chmod(dir, 0o700)
	if _, err := fmt.Fprint(w, "retour\n"); err != nil {
		t.Fatalf("the log should come back: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "retour\n" {
		t.Errorf("log = %q", data)
	}
	w.Close()
	if _, err := fmt.Fprint(w, "après\n"); err == nil {
		t.Error("a closed log should stay closed")
	}
}
