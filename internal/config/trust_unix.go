//go:build !windows

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// ErrUntrustedConfig is wrapped by the error checkTrusted returns.
var ErrUntrustedConfig = errors.New("config file is not trusted to define programs to run")

// checkTrusted refuses a config file that defines argv to execute
// (password_command, connect.via exec) unless only its owner could have written
// it: it, and its immediate parent directory, must be owned by the effective
// user or root and not be group- or world-writable. A sticky parent directory
// is accepted (others cannot rename or replace the file). There is no
// private-group exception: a 0664 file is refused.
//
// f is the descriptor whose bytes were parsed; path is only used to find the
// parent directory and to name the files in the message.
func checkTrusted(f *os.File, path string) error {
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("checking config %s: %w", path, err)
	}
	if msg := trustViolation(fi, path, false, os.Geteuid()); msg != "" {
		return fmt.Errorf("%w: %s", ErrUntrustedConfig, msg)
	}
	dir := filepath.Dir(path)
	di, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("checking config directory %s: %w", dir, err)
	}
	if msg := trustViolation(di, dir, true, os.Geteuid()); msg != "" {
		return fmt.Errorf("%w: %s", ErrUntrustedConfig, msg)
	}
	return nil
}

// trustViolation describes why fi (the file or directory at path) is not
// trusted, or returns "" when it is.
func trustViolation(fi fs.FileInfo, path string, isDir bool, euid int) string {
	what := "file"
	if isDir {
		what = "directory"
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if uid := int(st.Uid); uid != euid && uid != 0 {
			return fmt.Sprintf("%s %s is owned by uid %d, not you (uid %d) or root; fix: sudo chown %d %s",
				what, path, uid, euid, euid, path)
		}
	}
	mode := fi.Mode()
	sticky := isDir && mode&fs.ModeSticky != 0
	if mode.Perm()&0o022 != 0 && !sticky {
		return fmt.Sprintf("%s %s has mode %04o and is writable by group or others; "+
			"it defines programs tusk would run (password_command or connect.via exec); fix: chmod go-w %s",
			what, path, mode.Perm(), path)
	}
	return ""
}
