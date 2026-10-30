// Package service installs the agent as a Windows service or a systemd unit, so that it starts with
// the machine and comes back after a crash.
package service

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	Name        = "printagent"
	DisplayName = "printagent"
	Description = "Relève en SNMP, en lecture seule, les compteurs et les consommables des imprimantes du réseau."
	// ExitFatal ends the agent on purpose (refused token, invalid configuration). Neither Windows
	// nor systemd restarts it then: a restart would fail the same way.
	ExitFatal = 3
)

// After a crash, Windows restarts the service after these delays, the last one for every later
// crash, and starts counting again after ResetPeriod without one.
var RestartDelays = []time.Duration{time.Minute, time.Minute, 5 * time.Minute}

const ResetPeriod = 24 * time.Hour

var ErrUnsupported = errors.New("service : Windows ou Linux (systemd) seulement ; sur ce système, lancer printagent service run")

// Spec is how the service runs the agent.
type Spec struct {
	Exe  string
	Args []string
	// DataDir is the only directory the agent writes to.
	DataDir string
}

// UnitFile is the systemd unit of the agent: started once the network is up, restarted a minute
// after a crash but not after ExitFatal, and allowed to write in its data directory only.
func UnitFile(spec Spec) string {
	cmd := []string{quote(spec.Exe)}
	for _, a := range spec.Args {
		cmd = append(cmd, quote(a))
	}
	return fmt.Sprintf(`[Unit]
Description=%s
Wants=network-online.target
After=network-online.target

[Service]
ExecStart=%s
Restart=always
RestartSec=60
RestartPreventExitStatus=%d
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ReadWritePaths=%s

[Install]
WantedBy=multi-user.target
`, Description, strings.Join(cmd, " "), ExitFatal, quote(spec.DataDir))
}

func quote(s string) string {
	if strings.ContainsAny(s, " \t\"'\\") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
	}
	return s
}

// CopyExecutable puts the running program at dst, where the service runs it from, so that the
// service does not depend on a download folder. Nothing is copied when it already runs from there.
func CopyExecutable(dst string) error {
	src, err := os.Executable()
	if err != nil {
		return err
	}
	if s, err := filepath.EvalSymlinks(src); err == nil {
		src = s
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	if dstInfo, err := os.Stat(dst); err == nil && os.SameFile(srcInfo, dstInfo) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(out, in)
	if err := errors.Join(cerr, out.Close()); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%w (un printagent en marche utilise peut-être ce fichier : printagent service stop, puis recommencer)", err)
	}
	return nil
}
