//go:build !windows

package config

import "os"

// secureDir creates dir for its owner only: it holds the token of the agent.
func secureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}
