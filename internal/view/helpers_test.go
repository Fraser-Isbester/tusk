package view

import (
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rivo/tview"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/render"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("mergeComments", func() {
	It("merges sqlcommenter tags across statements, later statements winning", func() {
		q := "BEGIN /*route='/a',framework='rails'*/; UPDATE t SET x = 1 /*controller='orders',route='/b'*/; COMMIT"
		Expect(mergeComments(q)).To(Equal(client.SQLComment{Route: "/b", Controller: "orders", Framework: "rails"}))
	})
})

var _ = Describe("formatSQL", func() {
	It("breaks major clauses onto their own lines and indents conditions", func() {
		in := "SELECT a, b FROM t LEFT JOIN u ON t.id = u.id WHERE a = 1 AND b > 1 ORDER BY a LIMIT 5"
		Expect(formatSQL(in)).To(Equal(
			"SELECT a, b\nFROM t\nLEFT JOIN u\n  ON t.id = u.id\nWHERE a = 1\n  AND b > 1\nORDER BY a\nLIMIT 5"))
	})

	It("does not split inside string literals or identifiers containing keywords", func() {
		in := "select * from orders where note = 'select from where' and created_on > now()"
		Expect(formatSQL(in)).To(Equal(
			"select *\nFROM orders\nWHERE note = 'select from where'\n  AND created_on > now()"))
	})

	It("leaves keyword-free text untouched", func() {
		Expect(formatSQL("vacuum analyze t")).To(Equal("vacuum analyze t"))
	})

	It("only changes whitespace and keyword case", func() {
		for _, q := range sqlCorpus {
			norm := func(s string) string { return strings.ToUpper(strings.Join(strings.Fields(s), "")) }
			Expect(norm(formatSQL(q))).To(Equal(norm(q)), q)
		}
	})
})

var _ = Describe("highlightSQL", func() {
	It("colors keywords, literals, numbers, and comments with distinct tags", func() {
		Expect(highlightSQL("SELECT 'x' FROM t WHERE id = 42 -- note")).To(Equal(
			"[#5F87FF]SELECT[-] [#00D700]'x'[-] [#5F87FF]FROM[-] t [#5F87FF]WHERE[-] id = [#FFD700]42[-] [#585858]-- note[-]"))
	})

	It("does not color keywords or numbers inside literals and comments", func() {
		Expect(highlightSQL("'select 1' /* from 2 */")).To(Equal("[#00D700]'select 1'[-] [#585858]/* from 2 */[-]"))
	})

	It("never changes the visible text", func() {
		for _, q := range sqlCorpus { // corpus has no '[', so tview renders q itself verbatim
			Expect(tview.TaggedStringWidth(highlightSQL(q))).To(Equal(tview.TaggedStringWidth(q)), q)
		}
	})

	It("renders query text containing brackets verbatim", func() {
		// The output is fed to tview with dynamic colors on, so unescaped
		// JSON/array literals like '["a"]' or '[red]' would parse as style tags.
		for _, q := range []string{
			`SELECT '["a","b"]'::jsonb`, "SELECT '[red]'", "SELECT arr[1:2]",
			"SELECT x[red] FROM t", "SELECT '[a[' FROM t[-]", "/* [::b] */ SELECT [42]",
			"SELECT [select] /* [red] */ [", "[[]]", "SELECT x[#5F87FF]",
			`SELECT x[::b: "1`, // unclosed '[' that tview would pair with a color tag
		} {
			Expect(tview.TaggedStringWidth(highlightSQL(q))).To(Equal(utf8.RuneCountInString(q)), q)
		}
	})
})

var _ = Describe("highlightSQL with brackets", func() {
	It("still colors the rest of a query that has bracketed literals", func() {
		Expect(highlightSQL("SELECT arr[1:2] FROM t")).To(Equal(
			"[#5F87FF]SELECT[-] arr[[:][#FFD700]1[-]:[#FFD700]2[-]] [#5F87FF]FROM[-] t"))
		Expect(highlightSQL("SELECT '[red]'")).To(Equal("[#5F87FF]SELECT[-] [#00D700]'[[:]red]'[-]"))
	})

	It("leaves a comment or literal it can't color whole, including its contents", func() {
		// The comment ends between \r and \n, and the literal before a
		// combining mark, so neither can take a tag; nothing inside them may.
		Expect(highlightSQL("SELECT 1 -- 'x' 42\r\nSELECT 2")).To(Equal(
			"[#5F87FF]SELECT[-] [#FFD700]1[-] -- 'x' 42\r\n[#5F87FF]SELECT[-] [#FFD700]2[-]"))
		Expect(highlightSQL("SELECT 'a 1 FROM'\u0301")).To(Equal("[#5F87FF]SELECT[-] 'a 1 FROM'\u0301"))
	})

	It("shows exactly the query's own text, whatever its brackets", func() {
		for _, q := range bracketCorpus {
			Expect(visibleText(highlightSQL(q))).To(Equal(q), q)
		}
	})
})

var _ = Describe("escapeTags", func() {
	It("renders bracketed text verbatim, including URL and escaped-tag look-alikes", func() {
		for _, q := range bracketCorpus {
			Expect(visibleText(render.EscapeTags(q))).To(Equal(q), q)
		}
	})
})

// bracketCorpus holds query text tview would otherwise read as tags: style,
// URL and region tags, escaped-tag forms, and unclosed or nested brackets.
var bracketCorpus = []string{
	"SELECT '[red]'", `SELECT '["a","b"]'::jsonb`, "SELECT arr[1:2]",
	"SELECT '[:::https://example.com]'", "SELECT '[::b:SELECT]'", `x[::b: "1`,
	"SELECT '[a[]' FROM t", "[xx*/[][xSELECT", "[[red]]", "[[]]", "[", "]", "[]",
	"SELECT x[#5F87FF] FROM t[-]", `SELECT '[""]'`, "/* [::b] */ SELECT [42]",
	"SELECT '[日本]' -- [red]", "SELECT '[\u0301]'", "SELECT '[\u0301red]'", "[*x[]", "[日x[]",
	"SELECT '[e\u0301]'", "[👩\u200d💻]",
	// Tokens that end inside a grapheme are left uncolored rather than split.
	"SELECT ''\u0301", "SELECT\u0301 1", "-- note\r\nSELECT 1",
}

// visibleText is the text tview shows for tagged once it parses the tags.
func visibleText(tagged string) string {
	return tview.NewTextView().SetDynamicColors(true).SetText(tagged).GetText(true)
}

var _ = Describe("celVars", func() {
	// The rule form's autocomplete list is a hand-maintained copy of the CEL
	// environment; drift means users can't discover (or are offered invalid) fields.
	DescribeTable("offers exactly the variables the rules engine declares",
		func(rt rules.ResourceType) {
			env, err := rules.EnvForResource(rt)
			Expect(err).NotTo(HaveOccurred())
			declared := map[string]bool{}
			for _, v := range env.Variables() {
				declared[v.Name()] = true
			}
			Expect(celVars(string(rt))).To(ConsistOf(slices.Collect(maps.Keys(declared))))
		},
		Entry("query", rules.ResourceQuery),
		Entry("transaction", rules.ResourceTransaction),
		Entry("lock", rules.ResourceLock),
	)

	It("offers nothing for an unknown resource", func() {
		Expect(celVars("bogus")).To(BeNil())
	})
})

var _ = Describe("lastToken", func() {
	DescribeTable("returns the identifier being typed",
		func(in, want string) { Expect(lastToken(in)).To(Equal(want)) },
		Entry("bare", "dur", "dur"),
		Entry("after operator", "state == 'active' && dur", "dur"),
		Entry("after paren", "size(que", "que"),
		Entry("inside a string", "app == 'my", "my"),
		Entry("trailing space", "pid ", ""),
	)
})

var sqlCorpus = []string{
	"SELECT 1",
	"select * from orders where id = 42",
	"SELECT a, b FROM t LEFT JOIN u ON t.id = u.id WHERE a = 'x' AND b > 1 ORDER BY a DESC LIMIT 10",
	"UPDATE accounts SET balance = balance - 100 WHERE id = 7 RETURNING balance",
	"INSERT INTO t (a, b) VALUES (1, 'two') /*route='/x',controller='c'*/",
	"BEGIN; DELETE FROM sessions WHERE expires_at < now(); COMMIT",
	"WITH RECURSIVE r AS (SELECT 1 UNION SELECT n + 1 FROM r WHERE n < 5) SELECT * FROM r",
	"SELECT 'it''s', 'select from' -- trailing from where\n FROM t",
	"SELECT pg_sleep(30) /* action='charge' */",
	"SELECT name FROM users WHERE name LIKE 'é%' OR name IS NULL",
}
