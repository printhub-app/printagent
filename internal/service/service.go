// Package service installs the agent as a Windows service, a launchd daemon or a systemd unit, so
// that it starts with the machine and comes back after a crash.
package service

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	Name        = "printagent"
	DisplayName = "printagent"
	Description = "Relève en SNMP, en lecture seule, les compteurs et les consommables des imprimantes du réseau."
	// ExitFatal ends the agent on purpose (refused token, invalid configuration). Neither Windows
	// nor systemd restarts it then: a restart would fail the same way. The launchd job restarts
	// after any exit status but 0, so there the agent exits 0 instead (see Run in service_darwin.go).
	ExitFatal = 3
)

// After a crash, Windows restarts the service after these delays, the last one for every later
// crash, and starts counting again after ResetPeriod without one.
var RestartDelays = []time.Duration{time.Minute, time.Minute, 5 * time.Minute}

const ResetPeriod = 24 * time.Hour

// ErrNotInstalled is returned when a command needs the service and it does not exist.
var ErrNotInstalled = errors.New("le service printagent n'est pas installé : printagent service install")

var ErrUnsupported = errors.New("service : Windows, macOS ou Linux (systemd) seulement ; sur ce système, lancer printagent service run")

// SID is the security identifier Windows gives to the service itself, NT SERVICE\printagent, when
// its SID type is unrestricted: S-1-5-80 followed by the SHA-1 of its name in upper case, in UTF-16
// little endian, read as five 32-bit numbers. The folders of the agent are opened to this SID
// alone, so that no other service running as LocalService can read the token.
func SID(name string) string {
	h := sha1.New()
	for _, u := range utf16.Encode([]rune(strings.ToUpper(name))) {
		binary.Write(h, binary.LittleEndian, u)
	}
	sum := h.Sum(nil)
	sid := "S-1-5-80"
	for i := 0; i < len(sum); i += 4 {
		sid += fmt.Sprintf("-%d", binary.LittleEndian.Uint32(sum[i:]))
	}
	return sid
}

// ErrInstalled is returned by Install, and checked by install before it writes anything, when the
// service already exists.
var ErrInstalled = errors.New("le service printagent est déjà installé : printagent service uninstall, puis recommencer (les relevés sont gardés)")

// Spec is how the service runs the agent.
type Spec struct {
	Exe  string
	Args []string
	// DataDir is the only directory the agent writes to.
	DataDir string
}

// UnitFile is the systemd unit of the agent: started once the network is up, restarted a minute
// after a crash but not after ExitFatal, and allowed to write in its data directory only. It runs
// as root, which owns the config and secrets, but without any capability: root then reads and
// writes only the files it owns, and cannot load modules, change the clock or open raw sockets.
// AF_NETLINK lists the network interfaces, to find the local networks.
func UnitFile(spec Spec) string {
	// systemd expands %x specifiers everywhere, and $VAR in ExecStart: both are doubled to stay as
	// written.
	cmd := []string{execArg(spec.Exe)}
	for _, a := range spec.Args {
		cmd = append(cmd, execArg(a))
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
CapabilityBoundingSet=
AmbientCapabilities=
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
UMask=0077
ReadWritePaths=%s

[Install]
WantedBy=multi-user.target
`, Description, strings.Join(cmd, " "), ExitFatal, quote(noSpecifiers(spec.DataDir)))
}

func execArg(s string) string {
	return quote(strings.ReplaceAll(noSpecifiers(s), "$", "$$"))
}

func noSpecifiers(s string) string { return strings.ReplaceAll(s, "%", "%%") }

func quote(s string) string {
	if strings.ContainsAny(s, " \t\"'\\") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
	}
	return s
}

// Plist is the launchd job of the agent: loaded at boot from /Library/LaunchDaemons and run as
// root, the default of the system domain. KeepAlive restarts it when it fails, a crash or a kill,
// but not when it exits 0. ThrottleInterval keeps a minute at least between two starts, so that an
// agent that crashes at start comes back once a minute, as with RestartSec for systemd. ExitTimeOut
// leaves it 20 seconds to finish an SNMP request or an upload when it is stopped, as on Windows,
// instead of the 5 seconds of launchd.
func Plist(spec Spec) string {
	var args strings.Builder
	for _, a := range append([]string{spec.Exe}, spec.Args...) {
		fmt.Fprintf(&args, "\t\t<string>%s</string>\n", xmlText(a))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
%s	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>60</integer>
	<key>ExitTimeOut</key>
	<integer>20</integer>
</dict>
</plist>
`, Name, args.String())
}

func xmlText(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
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
