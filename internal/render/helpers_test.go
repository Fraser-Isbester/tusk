package render

import (
	"time"
	"unicode/utf8"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("FormatDuration", func() {
	DescribeTable("picks a unit by magnitude",
		func(d time.Duration, want string) { Expect(FormatDuration(d)).To(Equal(want)) },
		Entry("sub-second", 250*time.Millisecond, "250ms"),
		Entry("zero", time.Duration(0), "0ms"),
		Entry("seconds", 1500*time.Millisecond, "1.5s"),
		Entry("just under a minute", 59*time.Second, "59.0s"),
		Entry("minutes", 61*time.Second, "1m1s"),
		Entry("hours drop seconds", 2*time.Hour+3*time.Minute+59*time.Second, "2h3m"),
		Entry("days stay in hours", 50*time.Hour, "50h0m"),
	)
})

var _ = Describe("FormatSize", func() {
	DescribeTable("uses binary units with one decimal",
		func(b int64, want string) { Expect(FormatSize(b)).To(Equal(want)) },
		Entry("bytes", int64(1023), "1023 B"),
		Entry("KB boundary", int64(1024), "1.0 KB"),
		Entry("MB", int64(5*1024*1024+512*1024), "5.5 MB"),
		Entry("GB boundary", int64(1<<30), "1.0 GB"),
		Entry("TB", int64(3<<40), "3.0 TB"),
	)
})

var _ = Describe("TimeAgo", func() {
	It("renders a nil time as never", func() {
		Expect(TimeAgo(nil)).To(Equal("never"))
	})

	// Entries carry offsets, not timestamps: Entry arguments are evaluated at
	// tree construction, so a time.Now() there would age by however long the
	// specs that run first take.
	DescribeTable("renders relative times",
		func(offset time.Duration, want string) {
			t := time.Now().Add(-offset)
			Expect(TimeAgo(&t)).To(Equal(want))
		},
		Entry("seconds", 5*time.Second, "5s ago"),
		Entry("minutes", 3*time.Minute+5*time.Second, "3m ago"),
		Entry("hours", 5*time.Hour+time.Minute, "5h ago"),
		Entry("days", 49*time.Hour, "2d ago"),
	)
})

var _ = Describe("Truncate", func() {
	DescribeTable("caps length, marking the cut with an ellipsis",
		func(s string, n int, want string) {
			got := Truncate(s, n)
			Expect(got).To(Equal(want))
			Expect(len(got)).To(BeNumerically("<=", n))
		},
		Entry("fits", "SELECT 1", 8, "SELECT 1"),
		Entry("cut", "SELECT * FROM orders", 10, "SELECT ..."),
		Entry("tiny limit has no room for ellipsis", "SELECT", 3, "SEL"),
	)

	DescribeTable("counts characters, not bytes",
		func(s string, n int, want string) { Expect(Truncate(s, n)).To(Equal(want)) },
		Entry("multi-byte text that fits is kept whole", "café", 4, "café"),
		Entry("cut lands between characters", "日本語のクエリ", 5, "日本..."),
		Entry("tiny limit", "ünï", 2, "ün"),
	)

	It("never splits a multi-byte character", func() {
		for n := 4; n < 16; n++ {
			Expect(utf8.ValidString(Truncate("SELECT 'café ünïcødé 日本語'", n))).To(BeTrue(), "n=%d", n)
		}
	})
})

var _ = Describe("CountStatements", func() {
	DescribeTable("counts non-empty ;-separated statements, minimum one",
		func(q string, want int) { Expect(CountStatements(q)).To(Equal(want)) },
		Entry("single", "SELECT 1", 1),
		Entry("trailing semicolon", "SELECT 1;", 1),
		Entry("multi", "BEGIN; UPDATE t SET x = 1; COMMIT;", 3),
		Entry("empty", "", 1),
		Entry("only separators", " ; ; ", 1),
	)
})

var _ = Describe("ViolationIcon", func() {
	v := func(action string, kind rules.EventKind) rules.Violation {
		return rules.Violation{ActionName: action, Events: []rules.ViolationEvent{{Kind: rules.EventDetected}, {Kind: kind}}}
	}
	DescribeTable("reflects the last lifecycle event",
		func(viol rules.Violation, want string) { Expect(ViolationIcon(viol)).To(Equal(want)) },
		Entry("detected only", rules.Violation{Events: []rules.ViolationEvent{{Kind: rules.EventDetected}}}, "[!]"),
		Entry("dry-run action", v("terminate", rules.EventAction), "[!]"),
		Entry("terminated", v("terminate", rules.EventSent), "[T]"),
		Entry("canceled", v("cancel", rules.EventSent), "[C]"),
		Entry("logged", v("log", rules.EventSent), "[L]"),
		Entry("error", v("cancel", rules.EventError), "[E]"),
		Entry("closed", v("cancel", rules.EventClosed), "[-]"),
	)
})
