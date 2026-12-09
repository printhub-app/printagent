//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetConsoleProcessList = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList")

// ownConsole tells whether the console window was opened for this program alone: a double click
// in the explorer, or the window of an elevated relaunch. It closes when the program ends, so the
// program waits for a key first. From a terminal, the shell shares the console.
func ownConsole() bool {
	if procGetConsoleProcessList.Find() != nil {
		return false
	}
	pids := make([]uint32, 4)
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return n == 1
}

// elevate starts the program again with the rights of an administrator, through the UAC prompt,
// when it does not have them. relaunched is true when the new window took over.
func elevate(args []string) (relaunched bool, err error) {
	if windows.GetCurrentProcessToken().IsElevated() {
		return false, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = syscall.EscapeArg(a)
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exe)
	params, _ := windows.UTF16PtrFromString(strings.Join(quoted, " "))
	dir, _ := os.Getwd()
	cwd, _ := windows.UTF16PtrFromString(dir)
	err = windows.ShellExecute(0, verb, file, params, cwd, windows.SW_NORMAL)
	if errors.Is(err, windows.ERROR_CANCELLED) {
		return false, errors.New("droits d'administrateur refusés : l'installation du service en a besoin. Relancez printagent et répondez Oui à la demande de Windows")
	}
	if err != nil {
		return false, fmt.Errorf("demande des droits d'administrateur : %w", err)
	}
	return true, nil
}
