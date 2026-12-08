package clipboard

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// nativeTimeout bounds one run of a native tool. They return at once; a tool
// that hangs (a dead X server) must not hang a copy.
const nativeTimeout = 2 * time.Second

// tool is a native clipboard program and the fixed arguments that make it read
// stdin into the clipboard (not the X primary selection).
type tool struct {
	name string
	args []string
}

var (
	pbcopy = tool{"pbcopy", nil}
	wlCopy = tool{"wl-copy", nil}
	xclip  = tool{"xclip", []string{"-selection", "clipboard"}}
	xsel   = tool{"xsel", []string{"--clipboard", "--input"}}
)

// RunFunc runs path with args, feeding stdin, and reports failure. The
// production one never uses a shell; specs substitute a recorder.
type RunFunc func(ctx context.Context, path string, args []string, stdin string) error

// NativeClipboard copies with a native tool found on PATH.
type NativeClipboard struct {
	t       tool
	path    string
	run     RunFunc
	timeout time.Duration
}

// Name is the tool's name, for diagnostics.
func (n *NativeClipboard) Name() string { return n.t.name }

// Copy runs the tool with the sanitized text on its stdin, never through a
// shell, with a short timeout.
func (n *NativeClipboard) Copy(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), n.timeout)
	defer cancel()
	if err := n.run(ctx, n.path, n.t.args, Sanitize(text)); err != nil {
		return fmt.Errorf("%s: %w", n.t.name, err)
	}
	return nil
}

// execRun is the production RunFunc. path comes from exec.LookPath on one of
// four fixed tool names and args are fixed per tool, so nothing from the
// database or the user reaches the command line; the text goes on stdin.
// Stdout and Stderr stay nil (/dev/null): xclip and wl-copy fork a background
// process that serves the selection and keeps inherited pipes open, which
// would make a captured run block until the timeout.
func execRun(ctx context.Context, path string, args []string, stdin string) error {
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // G204: path is from LookPath on a fixed allowlist, args are constants
	cmd.Stdin = strings.NewReader(stdin)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return errors.New("timed out")
		}
		return err
	}
	return nil
}

// find returns the first tool of candidates that is on PATH.
func find(env Env, candidates ...tool) (*NativeClipboard, bool) {
	for _, t := range candidates {
		if path, err := env.LookPath(t.name); err == nil && path != "" {
			return &NativeClipboard{t: t, path: path, run: env.run(), timeout: env.timeout()}, true
		}
	}
	return nil, false
}

// localTools lists the native tools that fit the local display, best first,
// and is empty when no display is evident: macOS always has one (pbcopy); on
// other systems a Wayland or X11 display must be named by the environment.
func localTools(env Env) []tool {
	if env.GOOS == "darwin" {
		return []tool{pbcopy}
	}
	var ts []tool
	if env.Getenv("WAYLAND_DISPLAY") != "" {
		ts = append(ts, wlCopy)
	}
	if env.Getenv("DISPLAY") != "" {
		ts = append(ts, xclip, xsel)
	}
	return ts
}

// anyTools is every tool, for the explicit native mode, which does not
// require that a display be evident.
func anyTools(env Env) []tool {
	if env.GOOS == "darwin" {
		return []tool{pbcopy}
	}
	if env.Getenv("WAYLAND_DISPLAY") != "" {
		return []tool{wlCopy, xclip, xsel, pbcopy}
	}
	return []tool{xclip, xsel, wlCopy, pbcopy}
}
