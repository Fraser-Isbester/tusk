package clipboard_test

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"unicode/utf8"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/clipboard"
)

// decode returns the text carried by an OSC 52 sequence, failing the spec if
// the framing is wrong.
func decode(seq string) string {
	GinkgoHelper()
	const prefix, suffix = "\x1b]52;c;", "\a"
	Expect(seq).To(HavePrefix(prefix))
	Expect(seq).To(HaveSuffix(suffix))
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(seq, prefix), suffix))
	Expect(err).NotTo(HaveOccurred())
	return string(raw)
}

var _ = Describe("ParseMode", func() {
	DescribeTable("accepts",
		func(in string, want clipboard.Mode) {
			got, err := clipboard.ParseMode(in)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		Entry("empty is auto", "", clipboard.Auto),
		Entry("auto", "auto", clipboard.Auto),
		Entry("osc52", "osc52", clipboard.OSC52),
		Entry("native", "native", clipboard.Native),
		Entry("off", "off", clipboard.Off),
		Entry("case and space", "  OSC52 ", clipboard.OSC52),
	)

	It("rejects anything else and names the choices", func() {
		_, err := clipboard.ParseMode("xclip")
		Expect(err).To(MatchError(And(ContainSubstring(`"xclip"`), ContainSubstring("auto, osc52, native or off"))))
	})
})

var _ = Describe("Sanitize", func() {
	It("keeps ordinary text, newlines, tabs and non-ASCII", func() {
		in := "SELECT 'héllo wörld'\n\tFROM t -- 日本語 ✓"
		Expect(clipboard.Sanitize(in)).To(Equal(in))
	})

	DescribeTable("removes",
		func(in, want string) { Expect(clipboard.Sanitize(in)).To(Equal(want)) },
		Entry("ESC sequences", "a\x1b[31mred\x1b[0mb", "a[31mred[0mb"),
		Entry("OSC and BEL", "x\x1b]0;title\ay", "x]0;titley"),
		Entry("NUL and other C0", "a\x00b\x01c\x08d", "abcd"),
		Entry("DEL", "a\x7fb", "ab"),
		Entry("carriage return", "line\rovertype\r\nnext", "lineovertype\nnext"),
		Entry("C1 controls (CSI is U+009B)", "a\u009b31mb\u0090c\u009dd", "a31mbcd"),
		Entry("bidi overrides", "a\u202eb\u2066c\u200fd", "abcd"),
	)

	It("replaces invalid UTF-8", func() {
		got := clipboard.Sanitize("ok\xff\xfeok")
		Expect(utf8.ValidString(got)).To(BeTrue())
		Expect(got).To(ContainSubstring("�"))
	})
})

var _ = Describe("EncodeOSC52", func() {
	It("frames the base64 of the text for the system clipboard", func() {
		seq, copied, total, truncated := clipboard.EncodeOSC52("SELECT 1")
		Expect(decode(seq)).To(Equal("SELECT 1"))
		Expect(truncated).To(BeFalse())
		Expect(copied).To(Equal(8))
		Expect(total).To(Equal(8))
	})

	It("sanitizes before encoding, so the payload cannot carry control bytes", func() {
		seq, _, _, _ := clipboard.EncodeOSC52("a\x1b]52;c;ZXZpbA==\ab")
		Expect(decode(seq)).NotTo(ContainSubstring("\x1b"))
		Expect(decode(seq)).NotTo(ContainSubstring("\a"))
	})

	It("handles UTF-8 and the empty string", func() {
		seq, _, _, _ := clipboard.EncodeOSC52("日本語 ✓")
		Expect(decode(seq)).To(Equal("日本語 ✓"))
		seq, copied, _, _ := clipboard.EncodeOSC52("")
		Expect(decode(seq)).To(BeEmpty())
		Expect(copied).To(BeZero())
	})

	Context("a payload at the limit", func() {
		It("is sent whole when it just fits", func() {
			text := strings.Repeat("a", clipboard.MaxOSC52Base64/4*3)
			seq, _, _, truncated := clipboard.EncodeOSC52(text)
			Expect(truncated).To(BeFalse())
			Expect(decode(seq)).To(Equal(text))
		})
	})

	Context("a payload over the limit", func() {
		var (
			seq            string
			copied, total  int
			truncated      bool
			text, got      string
			base64Capacity = clipboard.MaxOSC52Base64
		)

		BeforeEach(func() {
			// Multi-byte characters, so a byte cut would land mid-rune.
			text = strings.Repeat("é", 60000) // 120000 bytes
			seq, copied, total, truncated = clipboard.EncodeOSC52(text)
			got = decode(seq)
		})

		It("is cut to fit the terminal cap and says so", func() {
			Expect(truncated).To(BeTrue())
			Expect(total).To(Equal(len(text)))
			Expect(copied).To(BeNumerically("<", total))
			b64 := strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b]52;c;"), "\a")
			Expect(len(b64)).To(BeNumerically("<=", base64Capacity))
		})

		It("cuts on a character boundary and ends with a visible notice", func() {
			Expect(utf8.ValidString(got)).To(BeTrue())
			Expect(got).To(HavePrefix("éééé"))
			Expect(got).To(ContainSubstring("truncated by tusk"))
			Expect(got).To(ContainSubstring("copied"))
			Expect(got).To(ContainSubstring("120000"))
			body := got[:strings.Index(got, "\n-- [truncated")]
			Expect(len(body)).To(Equal(copied))
		})
	})

	It("never exceeds the cap whatever the length of the numbers in the notice", func() {
		for _, n := range []int{55501, 60000, 99999, 100000, 1234567} {
			seq, _, _, truncated := clipboard.EncodeOSC52(strings.Repeat("x", n))
			Expect(truncated).To(BeTrue())
			b64 := strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b]52;c;"), "\a")
			Expect(len(b64)).To(BeNumerically("<=", clipboard.MaxOSC52Base64), "length %d", n)
		}
	})
})

var _ = Describe("OSC52Clipboard", func() {
	It("writes one sequence per copy", func() {
		var seqs []string
		c := clipboard.NewOSC52(func(s string) error { seqs = append(seqs, s); return nil })
		Expect(c.Copy("hello")).To(Succeed())
		Expect(seqs).To(HaveLen(1))
		Expect(decode(seqs[0])).To(Equal("hello"))
	})

	It("reports truncation as a warning, after the text was sent", func() {
		var sent int
		c := clipboard.NewOSC52(func(string) error { sent++; return nil })
		err := c.Copy(strings.Repeat("x", 100000))
		var trunc *clipboard.TruncatedError
		Expect(errors.As(err, &trunc)).To(BeTrue())
		Expect(trunc.Total).To(Equal(100000))
		Expect(trunc.Copied).To(BeNumerically("<", 100000))
		Expect(sent).To(Equal(1))
	})

	It("surfaces a write failure instead of claiming success", func() {
		boom := errors.New("no tty")
		err := clipboard.NewOSC52(func(string) error { return boom }).Copy("x")
		Expect(err).To(MatchError(boom))
	})
})

type run struct {
	path  string
	args  []string
	stdin string
}

// machine describes an environment for Select.
type machine struct {
	goos  string
	env   map[string]string
	tools []string
	runs  []run
	fail  error
}

func (m *machine) Env() clipboard.Env {
	return clipboard.Env{
		GOOS:   m.goos,
		Getenv: func(k string) string { return m.env[k] },
		LookPath: func(name string) (string, error) {
			for _, t := range m.tools {
				if t == name {
					return "/fake/bin/" + name, nil
				}
			}
			return "", errors.New("not found")
		},
		Run: func(_ context.Context, path string, args []string, stdin string) error {
			m.runs = append(m.runs, run{path, args, stdin})
			return m.fail
		},
	}
}

var _ = Describe("Select", func() {
	var (
		m      *machine
		seqs   []string
		oscErr error
		osc    func(string) error
	)

	BeforeEach(func() {
		m = &machine{goos: "linux", env: map[string]string{"TERM": "xterm-256color"}}
		seqs, oscErr = nil, nil
		osc = func(s string) error { seqs = append(seqs, s); return oscErr }
	})

	Describe("auto", func() {
		It("uses only OSC 52 on a bastion: SSH session, no display", func() {
			m.env["SSH_CONNECTION"] = "10.0.0.1 5000 10.0.0.2 22"
			m.tools = []string{"xclip"} // present but useless over SSH
			m.env["DISPLAY"] = "localhost:10.0"
			sel := clipboard.Select(clipboard.Auto, m.Env(), osc)
			Expect(sel.Backends).To(Equal([]string{"osc52"}))
			Expect(sel.Clipboard.Copy("x")).To(Succeed())
			Expect(seqs).To(HaveLen(1))
			Expect(m.runs).To(BeEmpty())
		})

		It("uses only OSC 52 on a headless server", func() {
			m.tools = []string{"xclip", "wl-copy"} // installed, but no display evident
			sel := clipboard.Select(clipboard.Auto, m.Env(), osc)
			Expect(sel.Backends).To(Equal([]string{"osc52"}))
		})

		DescribeTable("adds a native tool when a local display is evident",
			func(goos string, env map[string]string, tools []string, want []string, wantArgs []string) {
				m.goos = goos
				for k, v := range env {
					m.env[k] = v
				}
				m.tools = tools
				sel := clipboard.Select(clipboard.Auto, m.Env(), osc)
				Expect(sel.Backends).To(Equal(want))
				Expect(sel.Clipboard.Copy("payload")).To(Succeed())
				Expect(seqs).To(HaveLen(1), "OSC 52 is still written: the terminal may ignore it silently")
				Expect(m.runs).To(HaveLen(1))
				Expect(m.runs[0].path).To(Equal("/fake/bin/" + want[1]))
				Expect(m.runs[0].args).To(Equal(wantArgs))
				Expect(m.runs[0].stdin).To(Equal("payload"))
			},
			Entry("macOS", "darwin", nil, []string{"pbcopy"}, []string{"osc52", "pbcopy"}, []string(nil)),
			Entry("Wayland", "linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, []string{"wl-copy", "xclip"}, []string{"osc52", "wl-copy"}, []string(nil)),
			Entry("X11 with xclip", "linux", map[string]string{"DISPLAY": ":0"}, []string{"xclip", "xsel"}, []string{"osc52", "xclip"}, []string{"-selection", "clipboard"}),
			Entry("X11 with only xsel", "linux", map[string]string{"DISPLAY": ":0"}, []string{"xsel"}, []string{"osc52", "xsel"}, []string{"--clipboard", "--input"}),
		)

		It("ignores a native tool whose display is not the one in the environment", func() {
			m.env["WAYLAND_DISPLAY"] = "wayland-0"
			m.tools = []string{"xclip"} // X tool, Wayland session with no DISPLAY
			sel := clipboard.Select(clipboard.Auto, m.Env(), osc)
			Expect(sel.Backends).To(Equal([]string{"osc52"}))
		})

		It("succeeds when the native tool fails but OSC 52 was written", func() {
			m.env["DISPLAY"] = ":0"
			m.tools = []string{"xclip"}
			m.fail = errors.New("cannot open display")
			sel := clipboard.Select(clipboard.Auto, m.Env(), osc)
			Expect(sel.Clipboard.Copy("x")).To(Succeed())
		})

		It("fails when every backend fails, naming each", func() {
			m.env["DISPLAY"] = ":0"
			m.tools = []string{"xclip"}
			m.fail = errors.New("cannot open display")
			sel := clipboard.Select(clipboard.Auto, m.Env(), func(string) error { return errors.New("no tty") })
			err := sel.Clipboard.Copy("x")
			Expect(err).To(MatchError(And(ContainSubstring("no tty"), ContainSubstring("xclip"))))
		})

		It("reports a native copy as complete even though OSC 52 had to truncate", func() {
			m.env["DISPLAY"] = ":0"
			m.tools = []string{"xclip"}
			sel := clipboard.Select(clipboard.Auto, m.Env(), osc)
			Expect(sel.Clipboard.Copy(strings.Repeat("x", 100000))).To(Succeed())
			Expect(m.runs[0].stdin).To(HaveLen(100000))
		})

		It("still warns about truncation when only OSC 52 carried it", func() {
			sel := clipboard.Select(clipboard.Auto, m.Env(), osc)
			var trunc *clipboard.TruncatedError
			Expect(errors.As(sel.Clipboard.Copy(strings.Repeat("x", 100000)), &trunc)).To(BeTrue())
		})

		It("does not write OSC 52 to a dumb terminal, and says nothing is available", func() {
			m.env["TERM"] = "dumb"
			sel := clipboard.Select(clipboard.Auto, m.Env(), osc)
			Expect(sel.Backends).To(BeEmpty())
			Expect(sel.Describe()).To(Equal("none"))
			Expect(sel.Clipboard.Copy("x")).To(MatchError(ContainSubstring("no clipboard available")))
			Expect(seqs).To(BeEmpty())
		})

		It("falls back to the native tool alone when TERM is unset", func() {
			delete(m.env, "TERM")
			m.env["DISPLAY"] = ":0"
			m.tools = []string{"xclip"}
			sel := clipboard.Select(clipboard.Auto, m.Env(), osc)
			Expect(sel.Backends).To(Equal([]string{"xclip"}))
		})
	})

	Describe("osc52", func() {
		It("never runs a native tool, even with a display", func() {
			m.env["DISPLAY"] = ":0"
			m.tools = []string{"xclip"}
			sel := clipboard.Select(clipboard.OSC52, m.Env(), osc)
			Expect(sel.Clipboard.Copy("x")).To(Succeed())
			Expect(m.runs).To(BeEmpty())
			Expect(seqs).To(HaveLen(1))
		})
	})

	Describe("native", func() {
		It("runs the first tool found without writing OSC 52, display evident or not", func() {
			m.tools = []string{"xsel"}
			sel := clipboard.Select(clipboard.Native, m.Env(), osc)
			Expect(sel.Backends).To(Equal([]string{"xsel"}))
			Expect(sel.Clipboard.Copy("hi")).To(Succeed())
			Expect(seqs).To(BeEmpty())
			Expect(m.runs[0].stdin).To(Equal("hi"))
		})

		It("explains when no tool is installed", func() {
			sel := clipboard.Select(clipboard.Native, m.Env(), osc)
			Expect(sel.Clipboard.Copy("x")).To(MatchError(ContainSubstring("no clipboard tool found")))
		})

		It("prefers wl-copy on Wayland and pbcopy on macOS", func() {
			m.env["WAYLAND_DISPLAY"] = "wayland-0"
			m.tools = []string{"xclip", "wl-copy"}
			Expect(clipboard.Select(clipboard.Native, m.Env(), osc).Backends).To(Equal([]string{"wl-copy"}))
			m.goos = "darwin"
			m.tools = []string{"pbcopy", "xclip"}
			Expect(clipboard.Select(clipboard.Native, m.Env(), osc).Backends).To(Equal([]string{"pbcopy"}))
		})

		It("reports a tool failure", func() {
			m.tools = []string{"xclip"}
			m.fail = errors.New("exit status 1")
			err := clipboard.Select(clipboard.Native, m.Env(), osc).Clipboard.Copy("x")
			Expect(err).To(MatchError(And(ContainSubstring("xclip"), ContainSubstring("exit status 1"))))
		})

		It("strips control characters from what the tool receives", func() {
			m.tools = []string{"xclip"}
			Expect(clipboard.Select(clipboard.Native, m.Env(), osc).Clipboard.Copy("a\x1b[2Jb\rc")).To(Succeed())
			Expect(m.runs[0].stdin).To(Equal("a[2Jbc"))
		})
	})

	Describe("off", func() {
		It("copies nothing and says why", func() {
			m.env["DISPLAY"] = ":0"
			m.tools = []string{"xclip"}
			sel := clipboard.Select(clipboard.Off, m.Env(), osc)
			Expect(sel.Clipboard.Copy("x")).To(MatchError(clipboard.ErrDisabled))
			Expect(seqs).To(BeEmpty())
			Expect(m.runs).To(BeEmpty())
		})
	})
})
