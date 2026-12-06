//go:build windows

package config

import (
	"errors"
	"os"
)

// ErrUntrustedConfig mirrors the Unix declaration; it is never returned here.
var ErrUntrustedConfig = errors.New("config file is not trusted to define programs to run")

// checkTrusted is a no-op: Windows has no POSIX owner/mode bits to check.
func checkTrusted(*os.File, string) error { return nil }
