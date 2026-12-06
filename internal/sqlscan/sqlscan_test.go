package sqlscan_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/sqlscan"
)

func TestSqlscan(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Sqlscan Suite")
}

// stmts returns the text of each statement the scanner found.
func stmts(sql string, opts sqlscan.Options) []string {
	r := sqlscan.Scan(sql, opts)
	out := make([]string, 0, len(r.Statements))
	for _, s := range r.Statements {
		out = append(out, sql[s.Start:s.End])
	}
	return out
}

var _ = Describe("Scan", func() {
	var std sqlscan.Options

	Describe("statement boundaries", func() {
		DescribeTable("splits on semicolons that are real",
			func(sql string, want ...string) {
				Expect(stmts(sql, std)).To(Equal(want))
			},
			Entry("one statement", "SELECT 1", "SELECT 1"),
			Entry("trailing semicolon", "SELECT 1;", "SELECT 1"),
			Entry("trailing semicolons and space", "SELECT 1 ;; \n ; ", "SELECT 1"),
			Entry("two statements", "SELECT 1; SELECT 2", "SELECT 1", "SELECT 2"),
			Entry("the injection shape", "SELECT 1; CREATE TABLE explain_pwned()", "SELECT 1", "CREATE TABLE explain_pwned()"),
			Entry("only semicolons", ";;;"),
			Entry("empty", ""),
			Entry("only whitespace and comments", "  -- nothing\n /* here */ "),
			Entry("leading comment is not part of the statement", "/* tag */ SELECT 1 -- trailing", "SELECT 1"),
			Entry("semicolon in a string", "SELECT 'a;b'", "SELECT 'a;b'"),
			Entry("doubled quote in a string", "SELECT 'it''s; fine'; SELECT 2", "SELECT 'it''s; fine'", "SELECT 2"),
			Entry("semicolon in a quoted identifier", `SELECT "a;b" FROM t`, `SELECT "a;b" FROM t`),
			Entry("doubled quote in an identifier", `SELECT "a"";b"`, `SELECT "a"";b"`),
			Entry("semicolon in a line comment", "SELECT 1 -- ; DROP TABLE t\n, 2", "SELECT 1 -- ; DROP TABLE t\n, 2"),
			Entry("semicolon in a block comment", "SELECT 1 /* ; DROP TABLE t */ , 2", "SELECT 1 /* ; DROP TABLE t */ , 2"),
			Entry("nested block comments", "SELECT /* a /* b ; */ c ; */ 1", "SELECT /* a /* b ; */ c ; */ 1"),
			Entry("semicolon in anonymous dollar quote", "SELECT $$a;b$$", "SELECT $$a;b$$"),
			Entry("semicolon in tagged dollar quote", "DO $fn$ BEGIN PERFORM 1; END $fn$; SELECT 2", "DO $fn$ BEGIN PERFORM 1; END $fn$", "SELECT 2"),
			Entry("a different dollar tag inside does not close it", "SELECT $a$ $b$ ; $b$ $a$", "SELECT $a$ $b$ ; $b$ $a$"),
			Entry("E string with an escaped quote", `SELECT E'it\'s; here'; SELECT 2`, `SELECT E'it\'s; here'`, "SELECT 2"),
			Entry("U& string", `SELECT U&'d\0061t\+000061;'`, `SELECT U&'d\0061t\+000061;'`),
			Entry("a backslash in a plain string is literal", `SELECT 'a\'; SELECT 2`, `SELECT 'a\'`, "SELECT 2"),
		)

		DescribeTable("a line comment ends at CR as well as LF, as in the server's lexer",
			func(sql string, want ...string) {
				Expect(stmts(sql, std)).To(Equal(want))
			},
			Entry("the reported bypass", "SELECT 1 --\r; COMMIT; CREATE TABLE pwn_b(a int --\n)", "SELECT 1", "COMMIT", "CREATE TABLE pwn_b(a int --\n)"),
			Entry("lone CR then a real statement", "SELECT 1 --x\r; DROP TABLE t", "SELECT 1", "DROP TABLE t"),
			Entry("CRLF", "SELECT 1 --x\r\n; DROP TABLE t", "SELECT 1", "DROP TABLE t"),
			Entry("LF", "SELECT 1 --x\n; DROP TABLE t", "SELECT 1", "DROP TABLE t"),
			Entry("text after the comment stays in the statement", "SELECT 1 --x\r, 2", "SELECT 1 --x\r, 2"),
			Entry("a semicolon inside the comment is still inside it", "SELECT 1 --a;b\r, 2", "SELECT 1 --a;b\r, 2"),
			Entry("a CR inside a string does not end anything", "SELECT 'a\r--b'; SELECT 2", "SELECT 'a\r--b'", "SELECT 2"),
			Entry("a CR inside a block comment does not end anything", "SELECT /* \r ; */ 1", "SELECT /* \r ; */ 1"),
		)

		It("treats a backslash as an escape in plain strings when standard_conforming_strings is off", func() {
			sql := `SELECT 'a\'; DROP TABLE t; --'`
			Expect(stmts(sql, sqlscan.Options{BackslashEscapes: true})).To(Equal([]string{sql}))
			Expect(sqlscan.Scan(sql, std).Statements).To(HaveLen(2), "with standard strings the statement does end after the backslash")
		})
	})

	Describe("placeholders", func() {
		DescribeTable("finds $n outside strings, comments and dollar quotes",
			func(sql string, want ...int) {
				if len(want) == 0 {
					Expect(sqlscan.Scan(sql, std).Params).To(BeEmpty())
					return
				}
				Expect(sqlscan.Scan(sql, std).Params).To(Equal(want))
			},
			Entry("none", "SELECT 1"),
			Entry("one", "SELECT * FROM t WHERE id = $1", 1),
			Entry("several, once each, sorted", "SELECT $2, $1, $2, $10", 1, 2, 10),
			Entry("adjacent to punctuation", "SELECT ($1),$2::int", 1, 2),
			Entry("in a string", "SELECT '$1'"),
			Entry("in an E string", `SELECT E'\' $1'`),
			Entry("in a quoted identifier", `SELECT "$1"`),
			Entry("in a line comment", "SELECT 1 -- $1\n"),
			Entry("in a block comment", "SELECT 1 /* $1 */"),
			Entry("in a dollar quote", "SELECT $$ $1 $$"),
			Entry("in a tagged dollar quote", "SELECT $q$ $1 $q$"),
			Entry("inside an identifier", "SELECT a$1 FROM t"),
			Entry("after a dollar quote", "SELECT $$x$$, $3", 3),
			Entry("a lone dollar is not one", "SELECT $ , $a"),
		)

		It("HasParams follows Params", func() {
			Expect(sqlscan.Scan("SELECT $1", std).HasParams()).To(BeTrue())
			Expect(sqlscan.Scan("SELECT 1", std).HasParams()).To(BeFalse())
		})
	})

	Describe("clean ends", func() {
		DescribeTable("is not clean when the text stops inside something",
			func(sql string) { Expect(sqlscan.Scan(sql, std).Clean).To(BeFalse()) },
			Entry("string", "SELECT 'abc"),
			Entry("E string ending in a backslash", `SELECT E'abc\`),
			Entry("identifier", `SELECT "abc`),
			Entry("block comment", "SELECT 1 /* abc"),
			Entry("nested block comment", "SELECT 1 /* a /* b */ c"),
			Entry("dollar quote", "SELECT $$abc"),
			Entry("tagged dollar quote", "SELECT $t$abc$u$"),
			Entry("open parenthesis", "SELECT * FROM t WHERE id IN (1, 2,"),
			Entry("cut after a second statement began", "SELECT 1; SELECT 'x"),
		)

		DescribeTable("is clean otherwise",
			func(sql string) { Expect(sqlscan.Scan(sql, std).Clean).To(BeTrue()) },
			Entry("plain", "SELECT 1"),
			Entry("line comment with no newline", "SELECT 1 -- trailing"),
			Entry("balanced", "SELECT (1 + (2))"),
			Entry("empty", ""),
			Entry("closed quotes", `SELECT 'a', "b", $$c$$, /* d */ 1`),
		)
	})

	Describe("First", func() {
		DescribeTable("is the first word, lower case",
			func(sql, want string) { Expect(sqlscan.Scan(sql, std).First).To(Equal(want)) },
			Entry("select", "SELECT 1", "select"),
			Entry("after comments", "/* x */ -- y\n  With a AS (SELECT 1) SELECT * FROM a", "with"),
			Entry("after empty statements", ";; update t set a = 1", "update"),
			Entry("a parenthesized select", "(SELECT 1) UNION (SELECT 2)", "("),
			Entry("a string is not a word", "'select'", ""),
			Entry("a quoted identifier is not a keyword", `"select" 1`, ""),
			Entry("nothing", "  ", ""),
			Entry("a prefixed string is not a word", "E'x'", ""),
		)
	})

	It("never reads past the end on a lone opener", func() {
		for _, sql := range []string{"$", "$a", "$a$", "'", `"`, "/", "-", "/*", "E'", "U&", "U&'", "\\"} {
			Expect(func() { sqlscan.Scan(sql, std) }).NotTo(Panic(), sql)
		}
	})

	It("treats non-ASCII text as identifier characters", func() {
		Expect(stmts("SELECT größe FROM tabelle; SELECT 日本語", std)).To(Equal([]string{"SELECT größe FROM tabelle", "SELECT 日本語"}))
	})
})
