//go:build darwin

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const (
	plistPath = "/Library/LaunchDaemons/printagent.plist"
	// target names the job in the system domain of launchd, where daemons run as root.
	target = "system/" + Name
)

// launchdStarted tells whether launchd started the program: it is then its parent, process 1. In a
// terminal, the parent is the shell.
var launchdStarted = os.Getppid() == 1

// Supported checks that the program runs as root, before install writes anything. launchd is
// always there.
func Supported() error { return needRoot() }

// IsService tells whether launchd started the program.
func IsService() bool { return launchdStarted }

func needRoot() error {
	if os.Geteuid() != 0 {
		return errors.New("service : à lancer en root (sudo)")
	}
	return nil
}

// loaded tells whether launchd knows the job, running or not; print fails otherwise.
func loaded() bool {
	return exec.Command("launchctl", "print", target).Run() == nil
}

// Installed tells whether the job of the agent is in /Library/LaunchDaemons or known to launchd.
func Installed() (bool, error) {
	_, err := os.Stat(plistPath)
	return err == nil || loaded(), nil
}

// Install writes the job of the agent in /Library/LaunchDaemons, where launchd finds it at each
// boot, then loads it, which starts it.
func Install(spec Spec) error {
	if err := needRoot(); err != nil {
		return err
	}
	if ok, _ := Installed(); ok {
		return ErrInstalled
	}
	if err := os.WriteFile(plistPath, []byte(Plist(spec)), 0o644); err != nil {
		return err
	}
	if err := launchctl("bootstrap", "system", plistPath); err != nil {
		os.Remove(plistPath)
		return err
	}
	return nil
}

// Upgrade rewrites the job of an installed service, stopped, for this version, and loads it, which
// starts it.
func Upgrade(spec Spec) error {
	if err := needRoot(); err != nil {
		return err
	}
	if ok, _ := Installed(); !ok {
		return ErrNotInstalled
	}
	if loaded() {
		if err := launchctl("bootout", target); err != nil {
			return err
		}
	}
	if err := os.WriteFile(plistPath, []byte(Plist(spec)), 0o644); err != nil {
		return err
	}
	return launchctl("bootstrap", "system", plistPath)
}

// Uninstall unloads the job, which stops the agent, and removes it. The files of the agent stay.
func Uninstall() error {
	if err := needRoot(); err != nil {
		return err
	}
	_, statErr := os.Stat(plistPath)
	isLoaded := loaded()
	if statErr != nil && !isLoaded {
		return errors.New("le service printagent n'est pas installé")
	}
	if isLoaded {
		if err := launchctl("bootout", target); err != nil {
			return err
		}
	}
	if statErr != nil {
		return nil
	}
	return os.Remove(plistPath)
}

// Start loads the job, which starts it, or starts it again when it is loaded but stopped after a
// fatal error. kickstart leaves a running agent alone.
func Start() error {
	if err := needRoot(); err != nil {
		return err
	}
	if loaded() {
		return launchctl("kickstart", target)
	}
	if _, err := os.Stat(plistPath); err != nil {
		return errors.New("le service printagent n'est pas installé")
	}
	return launchctl("bootstrap", "system", plistPath)
}

// Stop unloads the job: KeepAlive would start again an agent that is only killed. The job stays
// in /Library/LaunchDaemons, so launchd starts it again at the next boot, as Windows and systemd
// do with a stopped service.
func Stop() error {
	if err := needRoot(); err != nil {
		return err
	}
	if loaded() {
		return launchctl("bootout", target)
	}
	if _, err := os.Stat(plistPath); err != nil {
		return errors.New("le service printagent n'est pas installé")
	}
	return nil
}

// Status describes the state of the service in a few words.
func Status() (string, error) {
	_, statErr := os.Stat(plistPath)
	out, err := exec.Command("launchctl", "print", target).Output()
	if err != nil && statErr != nil {
		return "", errors.New("le service printagent n'est pas installé")
	}
	state := "arrêté" // installed, but not loaded: stopped by service stop
	if err == nil {
		state = jobState(string(out))
	}
	if statErr == nil {
		list, _ := exec.Command("launchctl", "print-disabled", "system").Output()
		if !disabled(string(list)) {
			state += ", démarrage automatique"
		}
	}
	return state, nil
}

// jobState reads the state of a loaded job in what launchctl print says of it. Its own settings
// are indented by one tab, those of the blocks inside by two.
func jobState(print string) string {
	fields := map[string]string{}
	for _, line := range strings.Split(print, "\n") {
		if !strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "\t\t") {
			continue
		}
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " = "); ok {
			fields[k] = v
		}
	}
	switch s := fields["state"]; s {
	case "running":
		return "en marche"
	case "spawn scheduled":
		// After a crash, until a minute has passed since the last start (ThrottleInterval).
		return "redémarrage dans moins d'une minute"
	case "not running":
		// Stopped with status 0, which launchd leaves alone: after a fatal error (see Run), or a
		// SIGTERM that did not come from service stop. The log tells which.
		if fields["last exit code"] == "0" {
			return "arrêté (voir le journal)"
		}
		return "arrêté"
	default:
		return s
	}
}

// disabled reads launchctl print-disabled, which lists the jobs that launchd will not load:
// "printagent" => disabled, or => true on older systems.
func disabled(list string) bool {
	for _, line := range strings.Split(list, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " => ")
		if ok && k == `"`+Name+`"` {
			return v == "disabled" || v == "true"
		}
	}
	return false
}

// Run runs fn. launchd has no equivalent of RestartPreventExitStatus: the job is kept alive when it
// fails (KeepAlive, SuccessfulExit false), and any exit status but 0 is a failure. So when fn ends
// with an error under launchd, which it has written in the log, the program exits 0 and launchd
// leaves it stopped, since a restart would fail the same way. A crash or a kill still counts as a
// failure, and launchd starts the agent again.
func Run(ctx context.Context, fn func(context.Context) error) error {
	err := fn(ctx)
	if err != nil && IsService() {
		return nil
	}
	return err
}

func launchctl(args ...string) error {
	out, err := exec.Command("launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s : %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
