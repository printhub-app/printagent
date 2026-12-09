package service

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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
	e := UnitFile(Spec{Exe: "/usr/local/bin/printagent", Args: []string{"-data", "/srv/100%$HOME"}, DataDir: "/srv/100%$HOME"})
	if !strings.Contains(e, "-data /srv/100%%$$HOME\n") || !strings.Contains(e, "ReadWritePaths=/srv/100%%$HOME\n") {
		t.Errorf("%% and $ should be escaped for systemd:\n%s", e)
	}
}

func TestPlist(t *testing.T) {
	daemon := Spec{
		Exe:     "/usr/local/bin/printagent",
		Args:    []string{"service", "run", "-config", "/Library/Application Support/printagent/config.json", "-data", "/Library/Application Support/printagent"},
		DataDir: "/Library/Application Support/printagent",
	}
	p := Plist(daemon)
	for _, want := range []string{
		"<key>Label</key>\n\t<string>printagent</string>\n",
		"<array>\n\t\t<string>/usr/local/bin/printagent</string>\n\t\t<string>service</string>\n\t\t<string>run</string>\n",
		"<string>/Library/Application Support/printagent/config.json</string>\n",
		"<key>RunAtLoad</key>\n\t<true/>\n",
		"<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n",
		"<key>ThrottleInterval</key>\n\t<integer>60</integer>\n",
		"<key>ExitTimeOut</key>\n\t<integer>20</integer>\n",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the plist should hold %q:\n%s", want, p)
		}
	}
	odd := Spec{Exe: "/opt/a&b/<printagent>", Args: []string{"-data", `/srv/"x" & 'y'`}}
	if q := Plist(odd); !strings.Contains(q, "<string>/opt/a&amp;b/&lt;printagent&gt;</string>") {
		t.Errorf("paths should be escaped:\n%s", q)
	}

	// On macOS, plutil checks the files with the property list parser of the system.
	if _, err := exec.LookPath("plutil"); err != nil {
		t.Log("plutil not found: checked on macOS only")
		return
	}
	for _, spec := range []Spec{daemon, odd} {
		path := filepath.Join(t.TempDir(), "printagent.plist")
		if err := os.WriteFile(path, []byte(Plist(spec)), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("plutil", "-lint", path).CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint: %v %s", err, out)
		}
		out, err := exec.Command("plutil", "-convert", "json", "-o", "-", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		var job struct {
			Label            string
			ProgramArguments []string
			RunAtLoad        bool
			KeepAlive        map[string]bool
			ThrottleInterval int
			ExitTimeOut      int
		}
		if err := json.Unmarshal(out, &job); err != nil {
			t.Fatal(err)
		}
		args := append([]string{spec.Exe}, spec.Args...)
		if job.Label != Name || !slices.Equal(job.ProgramArguments, args) || !job.RunAtLoad || job.ThrottleInterval != 60 || job.ExitTimeOut != 20 {
			t.Errorf("plutil reads %+v", job)
		}
		if successfulExit, set := job.KeepAlive["SuccessfulExit"]; successfulExit || !set || len(job.KeepAlive) != 1 {
			t.Errorf("KeepAlive should hold SuccessfulExit false only: %v", job.KeepAlive)
		}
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

// Known service SIDs, as "sc showsid" prints them on any Windows machine.
func TestSID(t *testing.T) {
	for name, want := range map[string]string{
		"TrustedInstaller": "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464",
		"trustedinstaller": "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464",
	} {
		if got := SID(name); got != want {
			t.Errorf("SID(%s) = %s, want %s", name, got, want)
		}
	}
}
