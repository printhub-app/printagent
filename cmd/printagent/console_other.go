//go:build !windows

package main

// ownConsole is for the window of a double click, on Windows only.
func ownConsole() bool { return false }

// elevate does nothing outside Windows: service.Supported asks for sudo there.
func elevate([]string) (bool, error) { return false, nil }
