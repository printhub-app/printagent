//go:build linux

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const unitPath = "/etc/systemd/system/printagent.service"

// Supported checks that systemd runs the machine, and that the program runs as root, before install
// writes anything.
func Supported() error {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("service : systemd introuvable sur cette machine ; faire lancer printagent service run par le système de démarrage en place")
	}
	return needRoot()
}

// IsService is false: under systemd, the agent runs as in a terminal, its output going to the
// journal.
func IsService() bool { return false }

func needRoot() error {
	if os.Geteuid() != 0 {
		return errors.New("service : à lancer en root (sudo)")
	}
	return nil
}

// Installed tells whether the unit of the agent exists.
func Installed() (bool, error) {
	_, err := os.Stat(unitPath)
	return err == nil, nil
}

// Install writes the unit of the agent, then enables and starts it.
func Install(spec Spec) error {
	if err := needRoot(); err != nil {
		return err
	}
	if ok, _ := Installed(); ok {
		return ErrInstalled
	}
	if err := os.WriteFile(unitPath, []byte(UnitFile(spec)), 0o644); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	return systemctl("enable", "--now", Name)
}

// Upgrade rewrites the unit of an installed service, stopped, for this version, and starts it.
func Upgrade(spec Spec) error {
	if err := needRoot(); err != nil {
		return err
	}
	if ok, _ := Installed(); !ok {
		return ErrNotInstalled
	}
	if err := os.WriteFile(unitPath, []byte(UnitFile(spec)), 0o644); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	return systemctl("start", Name)
}

// Uninstall stops, disables and removes the unit. The files of the agent stay.
func Uninstall() error {
	if err := needRoot(); err != nil {
		return err
	}
	if _, err := os.Stat(unitPath); err != nil {
		return errors.New("le service printagent n'est pas installé")
	}
	if err := systemctl("disable", "--now", Name); err != nil {
		return err
	}
	if err := os.Remove(unitPath); err != nil {
		return err
	}
	return systemctl("daemon-reload")
}

func Start() error {
	if err := needRoot(); err != nil {
		return err
	}
	return systemctl("start", Name)
}

func Stop() error {
	if err := needRoot(); err != nil {
		return err
	}
	return systemctl("stop", Name)
}

// Status describes the state of the service in a few words.
func Status() (string, error) {
	if _, err := os.Stat(unitPath); err != nil {
		return "", errors.New("le service printagent n'est pas installé")
	}
	// Both commands exit with an error when the answer is no; the answer is on the output anyway.
	active, _ := exec.Command("systemctl", "is-active", Name).Output()
	enabled, _ := exec.Command("systemctl", "is-enabled", Name).Output()
	a := strings.TrimSpace(string(active))
	if a == "activating" {
		// After a crash, systemd waits RestartSec in this state too.
		sub, _ := exec.Command("systemctl", "show", "-p", "SubState", "--value", Name).Output()
		if strings.TrimSpace(string(sub)) == "auto-restart" {
			a = "auto-restart"
		}
	}
	state, ok := map[string]string{
		"active":       "en marche",
		"inactive":     "arrêté",
		"failed":       "arrêté après une erreur (voir le journal)",
		"activating":   "en cours de démarrage",
		"auto-restart": "redémarrage dans moins d'une minute",
		"deactivating": "en cours d'arrêt",
	}[a]
	if !ok {
		state = a
	}
	if strings.TrimSpace(string(enabled)) == "enabled" {
		state += ", démarrage automatique"
	}
	return state, nil
}

// Run runs fn: systemd starts and stops the agent like a program in a terminal.
func Run(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s : %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
