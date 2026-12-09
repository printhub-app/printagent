//go:build windows

package config

import (
	"os"

	"golang.org/x/sys/windows"
)

// secureDir creates dir and gives it to SYSTEM and the administrators alone: a folder under
// ProgramData is readable by every user otherwise, and this one holds the token of the agent.
// Files created inside inherit these rights.
func secureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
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
