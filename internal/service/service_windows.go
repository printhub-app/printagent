//go:build windows

package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func Supported() error { return nil }

// IsService tells whether the Windows service manager started the program.
func IsService() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

func connect() (*mgr.Mgr, error) {
	m, err := mgr.Connect()
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return nil, errors.New("accès refusé : lancer PowerShell en tant qu'administrateur")
	}
	return m, err
}

func open() (*mgr.Mgr, *mgr.Service, error) {
	m, err := connect()
	if err != nil {
		return nil, nil, err
	}
	s, err := m.OpenService(Name)
	if err != nil {
		m.Disconnect()
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return nil, nil, errors.New("le service printagent n'est pas installé")
		}
		return nil, nil, err
	}
	return m, s, nil
}

// Installed tells whether the service manager knows the service.
func Installed() (bool, error) {
	m, err := connect()
	if err != nil {
		return false, err
	}
	defer m.Disconnect()
	s, err := m.OpenService(Name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.Close()
	return true, nil
}

// account runs the service. LocalService has the rights of a plain user on the machine, where
// LocalSystem has every right; the agent needs no more than to read its config, write in its data
// folder and open network connections. Its own SID (SidType unrestricted) is what the folders of
// the agent are opened to.
const account = `NT AUTHORITY\LocalService`

// Install registers the service, run as LocalService, started automatically once the other
// services are up, and restarted after a crash. Then it starts it.
func Install(spec Spec) error {
	m, err := connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s, err := m.OpenService(Name); err == nil {
		s.Close()
		return ErrInstalled
	}
	s, err := m.CreateService(Name, spec.Exe, mgr.Config{
		DisplayName:      DisplayName,
		Description:      Description,
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true,
		ServiceStartName: account,
		SidType:          windows.SERVICE_SID_TYPE_UNRESTRICTED,
	}, spec.Args...)
	if err != nil {
		return fmt.Errorf("création du service : %w", err)
	}
	defer s.Close()
	actions := make([]mgr.RecoveryAction, len(RestartDelays))
	for i, d := range RestartDelays {
		actions[i] = mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: d}
	}
	if err := s.SetRecoveryActions(actions, uint32(ResetPeriod/time.Second)); err != nil {
		s.Delete()
		return fmt.Errorf("redémarrage automatique : %w", err)
	}
	if err := s.Start(); err != nil {
		return fmt.Errorf("service installé, mais pas démarré : %w", err)
	}
	return nil
}

// Upgrade brings an installed service, stopped, to the settings of this version, then starts it:
// run as LocalService with its own SID, which an install by printagent 0.3.2 or earlier ran as LocalSystem. The
// command line stays: it already runs the program from where install copied it.
func Upgrade(Spec) error {
	m, s, err := open()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	name, err := windows.UTF16PtrFromString(account)
	if err != nil {
		return err
	}
	// An empty password, not NULL, is what a change to LocalService takes.
	empty, _ := windows.UTF16PtrFromString("")
	nc := uint32(windows.SERVICE_NO_CHANGE)
	if err := windows.ChangeServiceConfig(s.Handle, nc, nc, nc, nil, nil, nil, nil, name, empty, nil); err != nil {
		return fmt.Errorf("compte du service : %w", err)
	}
	cfg, err := s.Config()
	if err != nil {
		return err
	}
	cfg.ServiceStartName, cfg.SidType = "", windows.SERVICE_SID_TYPE_UNRESTRICTED
	if err := s.UpdateConfig(cfg); err != nil {
		return fmt.Errorf("configuration du service : %w", err)
	}
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("service mis à jour, mais pas démarré : %w", err)
	}
	return nil
}

// Uninstall stops and removes the service. Its files stay.
func Uninstall() error {
	m, s, err := open()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	if err := stop(s); err != nil {
		return err
	}
	return s.Delete()
}

func Start() error {
	m, s, err := open()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return err
	}
	return nil
}

func Stop() error {
	m, s, err := open()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	return stop(s)
}

// stop asks the service to stop and waits for it, 30 seconds at most.
func stop(s *mgr.Service) error {
	status, err := s.Control(svc.Stop)
	if errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("arrêt du service : %w", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for status.State != svc.Stopped {
		if time.Now().After(deadline) {
			return errors.New("le service ne s'est pas arrêté en 30 secondes")
		}
		time.Sleep(300 * time.Millisecond)
		if status, err = s.Query(); err != nil {
			return err
		}
	}
	return nil
}

// Status describes the state of the service in a few words.
func Status() (string, error) {
	m, s, err := open()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	defer s.Close()
	st, err := s.Query()
	if err != nil {
		return "", err
	}
	state, ok := map[svc.State]string{
		svc.Stopped:         "arrêté",
		svc.StartPending:    "en cours de démarrage",
		svc.StopPending:     "en cours d'arrêt",
		svc.Running:         "en marche",
		svc.ContinuePending: "en cours de reprise",
		svc.PausePending:    "en cours de pause",
		svc.Paused:          "en pause",
	}[st.State]
	if !ok {
		state = fmt.Sprintf("état %d", st.State)
	}
	if st.State == svc.Stopped && st.ServiceSpecificExitCode == ExitFatal {
		state += " après une erreur (voir le journal)"
	}
	if cfg, err := s.Config(); err == nil && cfg.StartType == mgr.StartAutomatic {
		state += ", démarrage automatique"
	}
	return state, nil
}

// Run runs fn until the service manager stops the service, or as is in a terminal. When fn ends
// with an error, the service stops with ExitFatal, which Windows does not restart: only a crash is
// restarted.
func Run(ctx context.Context, fn func(context.Context) error) error {
	if !IsService() {
		return fn(ctx)
	}
	h := &handler{fn: fn}
	if err := svc.Run(Name, h); err != nil {
		return err
	}
	return h.err
}

type handler struct {
	fn  func(context.Context) error
	err error
}

func (h *handler) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.fn(ctx) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case h.err = <-done:
			if h.err != nil {
				return true, ExitFatal
			}
			return false, 0
		case req := <-requests:
			switch req.Cmd {
			case svc.Interrogate:
				status <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				// An SNMP request or an upload in progress gives up within its own timeout.
				status <- svc.Status{State: svc.StopPending, WaitHint: 20_000}
				cancel()
				select {
				case h.err = <-done:
				case <-time.After(20 * time.Second):
				}
				return false, 0
			}
		}
	}
}
