package clipboard

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Env is everything Select reads from the outside world, so specs can
// describe a machine.
type Env struct {
	GOOS     string
	Getenv   func(string) string
	LookPath func(string) (string, error)
	// Run executes a native tool; nil means the real thing.
	Run RunFunc
	// Timeout bounds one run of a native tool; zero means nativeTimeout.
	Timeout time.Duration
}

// OSEnv is the real environment.
func OSEnv() Env {
	return Env{GOOS: runtime.GOOS, Getenv: os.Getenv, LookPath: exec.LookPath}
}

func (e Env) run() RunFunc {
	if e.Run != nil {
		return e.Run
	}
	return execRun
}

func (e Env) timeout() time.Duration {
	if e.Timeout > 0 {
		return e.Timeout
	}
	return nativeTimeout
}

// overSSH reports an SSH session: a native tool there would fill the remote
// host's clipboard, which the user cannot paste from.
func (e Env) overSSH() bool {
	return e.Getenv("SSH_CONNECTION") != "" || e.Getenv("SSH_CLIENT") != "" || e.Getenv("SSH_TTY") != ""
}

// noTerminal reports a TERM that cannot carry escape sequences.
func (e Env) noTerminal() bool {
	t := e.Getenv("TERM")
	return t == "" || t == "dumb"
}

// Selection is the outcome of Select: the clipboard to use and the mechanisms
// behind it, for diagnostics.
type Selection struct {
	Clipboard Clipboard
	// Backends names the mechanisms in use, in order: "osc52", "xclip", ...
	Backends []string
}

// Describe is the backends joined with "+", or "none" when there are none.
func (s Selection) Describe() string {
	if len(s.Backends) == 0 {
		return "none"
	}
	return strings.Join(s.Backends, "+")
}

// Select builds the clipboard for mode. osc is the writer OSC 52 sequences
// go through; the caller makes it safe against the UI's own output.
//
//   - auto: OSC 52 (unless TERM is unset or dumb), and in addition a native
//     tool when not over SSH and a local display is evident. Both are
//     written because a terminal that ignores OSC 52 (GNOME Terminal) gives
//     no sign of it; the native tool's result is checked.
//   - osc52: OSC 52 only. native: the first native tool found, display
//     evident or not. off: nothing; Copy returns ErrDisabled.
//
// When nothing is usable, Copy returns an error that says why, so a copy
// never reports success it did not attempt.
func Select(mode Mode, env Env, osc func(seq string) error) Selection {
	switch mode {
	case Off:
		return Selection{Clipboard: failing{ErrDisabled}}
	case OSC52:
		return Selection{Clipboard: NewOSC52(osc), Backends: []string{"osc52"}}
	case Native:
		if n, ok := find(env, anyTools(env)...); ok {
			return Selection{Clipboard: n, Backends: []string{n.Name()}}
		}
		return Selection{Clipboard: failing{errors.New("no clipboard tool found on PATH (pbcopy, wl-copy, xclip, xsel)")}}
	}

	var backends []Clipboard
	var names []string
	if !env.noTerminal() {
		backends = append(backends, NewOSC52(osc))
		names = append(names, "osc52")
	}
	if !env.overSSH() {
		if n, ok := find(env, localTools(env)...); ok {
			backends = append(backends, n)
			names = append(names, n.Name())
		}
	}
	switch len(backends) {
	case 0:
		return Selection{Clipboard: failing{errors.New("no clipboard available: TERM does not support OSC 52 and no native tool was found")}}
	case 1:
		return Selection{Clipboard: backends[0], Backends: names}
	}
	return Selection{Clipboard: multi(backends), Backends: names}
}

// failing is a Clipboard that always fails with err.
type failing struct{ err error }

func (f failing) Copy(string) error { return f.err }

// multi writes to every backend, in order. It succeeds when at least one does,
// and then reports the truncation of the last that did, which is the one that
// holds the clipboard afterwards (native tools come last and copy in full).
type multi []Clipboard

func (m multi) Copy(text string) error {
	var errs []error
	var result error
	ok := false
	for _, c := range m {
		err := c.Copy(text)
		var trunc *TruncatedError
		switch {
		case err == nil:
			ok, result = true, nil
		case errors.As(err, &trunc):
			ok, result = true, err
		default:
			errs = append(errs, err)
		}
	}
	if !ok {
		return errors.Join(errs...)
	}
	return result
}

// ttyPath is the controlling terminal. tcell opens the same device for its own
// output.
const ttyPath = "/dev/tty"

// DevTTY returns a writer for OSC 52 sequences that opens the controlling
// terminal on first use and writes each sequence with one Write. It is not
// safe for concurrent use; the TUI calls it from its event loop only.
func DevTTY() func(seq string) error {
	var f *os.File
	return func(seq string) error {
		if f == nil {
			var err error
			f, err = os.OpenFile(ttyPath, os.O_WRONLY, 0) //nolint:gosec // G304: fixed path, not input
			if err != nil {
				return err
			}
		}
		_, err := f.WriteString(seq)
		if err != nil {
			_ = f.Close()
			f = nil
		}
		return err
	}
}
