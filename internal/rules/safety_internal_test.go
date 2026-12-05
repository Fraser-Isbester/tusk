package rules

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("matchGlob", func() {
	DescribeTable("matches `*` as any run of characters and nothing else specially",
		func(pattern, s string, want bool) {
			Expect(matchGlob(pattern, s)).To(Equal(want))
		},
		Entry("exact", "pg_dump", "pg_dump", true),
		Entry("exact differs", "pg_dump", "pg_dump2", false),
		Entry("prefix", "pgbackrest*", "pgbackrest-archive", true),
		Entry("prefix, empty tail", "pgbackrest*", "pgbackrest", true),
		Entry("prefix mismatch", "pgbackrest*", "xpgbackrest", false),
		Entry("suffix", "*_worker", "etl_worker", true),
		Entry("suffix mismatch", "*_worker", "etl_workers", false),
		Entry("middle", "a*c", "abbbc", true),
		Entry("middle needs both ends", "a*c", "abbb", false),
		Entry("several stars in order", "a*b*c", "a-b-c", true),
		Entry("several stars out of order", "a*b*c", "a-c-b", false),
		Entry("star alone", "*", "anything", true),
		Entry("star alone matches empty", "*", "", true),
		Entry("overlapping prefix and suffix", "ab*ba", "aba", false),
		Entry("case sensitive", "PG*", "pgdump", false),
		Entry("regex metacharacters are literal", "a.c", "abc", false),
		Entry("question mark is literal", "a?c", "abc", false),
	)
})
