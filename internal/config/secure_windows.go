//go:build windows

package config

import (
	"os"

	"golang.org/x/sys/windows"

	"github.com/printhub-app/printagent/internal/service"
)

// secureDir creates dir and gives it to SYSTEM, the administrators and the service itself alone
// (NT SERVICE\printagent, which runs as LocalService): a folder under ProgramData is readable by
// every user otherwise, and this one holds the token of the agent. Files inside, those already
// there included, inherit these rights.
func secureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + service.SID(service.Name) + ")")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}
