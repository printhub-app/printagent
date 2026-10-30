package service

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUnitFile(t *testing.T) {
	u := UnitFile(Spec{
		Exe:     "/usr/local/bin/printagent",
		Args:    []string{"service", "run", "-config", "/etc/printagent/config.json", "-data", "/var/lib/printagent"},
		DataDir: "/var/lib/printagent",
	})
	for _, want := range []string{
		"ExecStart=/usr/local/bin/printagent service run -config /etc/printagent/config.json -data /var/lib/printagent\n",
		"After=network-online.target\n", "Restart=always\n", "RestartSec=60\n", "RestartPreventExitStatus=3\n",
		"ProtectSystem=strict\n", "ReadWritePaths=/var/lib/printagent\n", "WantedBy=multi-user.target\n",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("the unit should hold %q:\n%s", want, u)
		}
	}
	q := UnitFile(Spec{Exe: "/opt/agent impression/printagent", Args: []string{"-data", `/srv/a"b`}, DataDir: "/srv/agent impression"})
	if !strings.Contains(q, `ExecStart="/opt/agent impression/printagent" -data "/srv/a\"b"`) || !strings.Contains(q, `ReadWritePaths="/srv/agent impression"`) {
		t.Errorf("paths with spaces or quotes should be quoted:\n%s", q)
	}
}

func TestCopyExecutable(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "bin", "printagent")
	if err := CopyExecutable(dst); err != nil {
		t.Fatal(err)
	}
	src, _ := os.Executable()
	si, _ := os.Stat(src)
	di, err := os.Stat(dst)
	if err != nil || di.Size() != si.Size() {
		t.Fatalf("the copy should be the running program: %v", err)
	}
	if runtime.GOOS != "windows" && di.Mode().Perm()&0o111 == 0 {
		t.Errorf("the copy should be executable, mode %v", di.Mode().Perm())
	}
	if _, err := os.Stat(dst + ".new"); !os.IsNotExist(err) {
		t.Error("no temporary file should be left")
	}
}
