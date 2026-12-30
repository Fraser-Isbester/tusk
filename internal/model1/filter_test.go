package model1

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestParseFilter_Substring(t *testing.T) {
	f := ParseFilter("select")
	if f.Empty() || f.IsRegex || f.Inverse || f.Invalid() {
		t.Fatalf("unexpected filter flags: %+v", f)
	}
	if !f.Match("alice", "SELECT * FROM users") {
		t.Fatal("expected case-insensitive substring match")
	}
	if f.Match("alice", "UPDATE users SET a = 1") {
		t.Fatal("expected non-matching row to return false")
	}
}

func TestParseFilter_Empty(t *testing.T) {
	for _, raw := range []string{"", "   ", "!", "-f", "/", "!/"} {
		f := ParseFilter(raw)
		if !f.Empty() {
			t.Errorf("ParseFilter(%q): expected Empty()=true, got %+v", raw, f)
		}
		if !f.Match("anything") {
			t.Errorf("ParseFilter(%q): empty filter should match everything", raw)
		}
	}
}

func TestParseFilter_Regex(t *testing.T) {
	f := ParseFilter(`/^(alice|bob)$`)
	if !f.IsRegex || f.Invalid() || f.Inverse {
		t.Fatalf("unexpected filter flags: %+v", f)
	}
	if !f.Match("Alice", "SELECT 1") {
		t.Fatal("expected case-insensitive regex match")
	}
	if f.Match("charlie", "SELECT 1") {
		t.Fatal("expected non-match for charlie")
	}

	// Explicit case-sensitive override inside regex.
	cs := ParseFilter(`/(?-i)^Alice$`)
	if cs.Invalid() {
		t.Fatalf("unexpected regex error: %v", cs.Err)
	}
	if !cs.Match("Alice") || cs.Match("alice") {
		t.Fatal("expected (?-i) to enforce case sensitivity")
	}
}

func TestParseFilter_InvalidRegex(t *testing.T) {
	f := ParseFilter(`/[unclosed`)
	if !f.IsRegex {
		t.Fatal("expected IsRegex=true")
	}
	if !f.Invalid() || f.Err == nil {
		t.Fatal("expected Invalid()=true and non-nil Err for invalid regex")
	}
	// Must not panic and should fall back to case-insensitive substring match.
	if !f.Match("foo [unclosed bar") {
		t.Fatal("expected fallback substring match on invalid regex")
	}
	if f.Match("foo bar") {
		t.Fatal("expected non-match on fallback substring")
	}
}

func TestParseFilter_Inverse(t *testing.T) {
	cases := []struct {
		raw   string
		field string
		want  bool
	}{
		{"!idle", "active", true},
		{"!idle", "idle in transaction", false},
		{"-f idle", "active", true},
		{"-f idle", "IDLE", false},
		{"!/^pg_", "app_user", true},
		{"!/^pg_", "pg_monitor", false},
		{"-f /^pg_", "app_user", true},
		{"-f /^pg_", "pg_stat", false},
	}
	for _, tc := range cases {
		f := ParseFilter(tc.raw)
		if !f.Inverse {
			t.Errorf("ParseFilter(%q): expected Inverse=true", tc.raw)
		}
		if got := f.Match(tc.field); got != tc.want {
			t.Errorf("ParseFilter(%q).Match(%q) = %v, want %v", tc.raw, tc.field, got, tc.want)
		}
	}
}

// The specs below cover what the tests above leave open: how each prefix form
// is read, and what a row with several fields, or none, does.
var _ = Describe("ParseFilter", func() {
	DescribeTable("reads the prefix forms",
		func(raw, pattern string, inverse, regex bool) {
			f := ParseFilter(raw)
			Expect(f.Raw).To(Equal(raw), "Raw keeps what was typed")
			Expect(f.Pattern).To(Equal(pattern), "Pattern")
			Expect(f.Inverse).To(Equal(inverse), "Inverse")
			Expect(f.IsRegex).To(Equal(regex), "IsRegex")
			Expect(f.Invalid()).To(BeFalse())
		},
		Entry("plain text is the pattern", "idle", "idle", false, false),
		Entry("space around the text is not part of it", "  idle  ", "idle", false, false),
		Entry("space inside the text is", "idle in", "idle in", false, false),
		Entry("! inverts", "!idle", "idle", true, false),
		Entry("space after ! is skipped", "! idle", "idle", true, false),
		Entry("-f and a space invert", "-f idle", "idle", true, false),
		Entry("-f and a tab invert", "-f\tidle", "idle", true, false),
		Entry("space after -f is skipped, however much", "-f   idle", "idle", true, false),
		Entry("-f run into the text is plain text", "-fidle", "-fidle", false, false),
		Entry("/ starts a regular expression", "/^pg_", "^pg_", false, true),
		Entry("a / further in is plain text", "a/b", "a/b", false, false),
		Entry("! before / inverts the expression", "!/^pg_", "^pg_", true, true),
		Entry("-f before / inverts the expression", "-f /^pg_", "^pg_", true, true),
		Entry("a lone -f has no pattern to invert", "-f", "", true, false),
		Entry("a lone ! has no pattern to invert", "!", "", true, false),
	)

	It("keeps the pattern of an expression that does not compile, with the error", func() {
		f := ParseFilter("!/[unclosed")
		Expect(f.Pattern).To(Equal("[unclosed"))
		Expect(f.Inverse).To(BeTrue())
		Expect(f.IsRegex).To(BeTrue())
		Expect(f.Err).To(HaveOccurred())
	})
})

var _ = Describe("Filter.Match", func() {
	DescribeTable("tests each field on its own",
		func(raw string, fields []string, want bool) {
			Expect(ParseFilter(raw).Match(fields...)).To(Equal(want))
		},
		Entry("one matching field is enough", "bob", []string{"alice", "bob"}, true),
		Entry("text matches whatever the case of the filter", "BOB", []string{"alice", "bob"}, true),
		Entry("text matches whatever the case of the field", "bob", []string{"ALICE", "BOB"}, true),
		Entry("an expression matches whatever the case of either", "/^BoB$", []string{"alice", "bOb"}, true),
		Entry("no matching field hides the row", "carol", []string{"alice", "bob"}, false),
		Entry("text never matches across two fields", "alicebob", []string{"alice", "bob"}, false),
		Entry("an anchored expression is anchored to each field", "/^bob$", []string{"alice", "bob"}, true),
		Entry("an expression never matches across two fields", "/alice.*bob", []string{"alice", "bob"}, false),
		Entry("a row with no fields matches nothing", "bob", nil, false),
		Entry("an empty filter keeps a row with no fields", "", nil, true),
		Entry("inverted, one matching field hides the row", "!bob", []string{"alice", "bob"}, false),
		Entry("inverted, a row is kept when no field matches", "!carol", []string{"alice", "bob"}, true),
		Entry("inverted, a row with no fields is kept", "!bob", nil, true),
		Entry("inverted, an expression that does not compile hides what holds its text", "!/[x", []string{"a [X b"}, false),
		Entry("inverted, an expression that does not compile keeps the rest", "!/[x", []string{"a b"}, true),
	)

	It("matches every row as the zero value", func() {
		Expect(Filter{}.Match("anything")).To(BeTrue())
		Expect(Filter{}.Match()).To(BeTrue())
	})
})
