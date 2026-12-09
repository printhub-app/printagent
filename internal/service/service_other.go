//go:build !windows && !linux && !darwin

package service

import "context"

// On other systems, the agent runs in a terminal only (printagent service run).

func Supported() error { return ErrUnsupported }

func IsService() bool { return false }

func Installed() (bool, error) { return false, nil }

func Install(Spec) error { return ErrUnsupported }

func Upgrade(Spec) error { return ErrUnsupported }

func Uninstall() error { return ErrUnsupported }

func Start() error { return ErrUnsupported }

func Stop() error { return ErrUnsupported }

func Status() (string, error) { return "", ErrUnsupported }

func Run(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }
