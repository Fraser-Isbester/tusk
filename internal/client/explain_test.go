package client_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
)

var _ = Describe("PlanExplain", func() {
	var env client.ExplainEnv

	BeforeEach(func() {
		env = client.ExplainEnv{ServerVersion: 160004, Database: "shop", TrackQuerySize: 1024, StandardStrings: true}
	})

	req := func(sql string) client.ExplainRequest {
		return client.ExplainRequest{SQL: sql, Database: "shop", Source: client.FromActivity}
	}
	refusal := func(r client.ExplainRequest, e client.ExplainEnv) *client.ExplainRefusal {
		GinkgoHelper()
		_, err := client.PlanExplain(r, e)
		var ref *client.ExplainRefusal
		Expect(err).To(HaveOccurred())
		Expect(err).To(BeAssignableToTypeOf(ref))
		return err.(*client.ExplainRefusal)
	}

	Describe("the EXPLAIN it builds", func() {
		It("is plain EXPLAIN with a fixed option list, then the statement on its own line", func() {
			p, err := client.PlanExplain(req("SELECT * FROM t WHERE id = 1"), env)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.SQL).To(Equal("EXPLAIN (SETTINGS, FORMAT TEXT)\nSELECT * FROM t WHERE id = 1"))
			Expect(p.Statement).To(Equal("SELECT * FROM t WHERE id = 1"))
			Expect(p.Generic).To(BeFalse())
		})

		DescribeTable("options by server version",
			func(version int, sql, wantHead string, wantGeneric bool) {
				env.ServerVersion = version
				p, err := client.PlanExplain(req(sql), env)
				Expect(err).NotTo(HaveOccurred())
				Expect(strings.SplitN(p.SQL, "\n", 2)[0]).To(Equal(wantHead))
				Expect(p.Generic).To(Equal(wantGeneric))
			},
			Entry("14, no placeholders", 140012, "SELECT 1", "EXPLAIN (SETTINGS, FORMAT TEXT)", false),
			Entry("15, no placeholders", 150007, "SELECT 1", "EXPLAIN (SETTINGS, FORMAT TEXT)", false),
			Entry("16, no placeholders", 160004, "SELECT 1", "EXPLAIN (SETTINGS, FORMAT TEXT)", false),
			Entry("16, placeholders: generic", 160004, "SELECT $1", "EXPLAIN (GENERIC_PLAN, SETTINGS, FORMAT TEXT)", true),
			Entry("17, placeholders: generic", 170002, "SELECT $1", "EXPLAIN (GENERIC_PLAN, SETTINGS, FORMAT TEXT)", true),
			Entry("18, placeholders: generic", 180000, "SELECT $1", "EXPLAIN (GENERIC_PLAN, SETTINGS, FORMAT TEXT)", true),
		)

		It("never contains ANALYZE in its options, whatever the statement says", func() {
			for _, sql := range []string{
				"SELECT 1", "SELECT $1", "DELETE FROM t", "SELECT 'analyze'", "SELECT 1 -- ANALYZE", "WITH a AS (SELECT 1) SELECT * FROM a",
			} {
				p, err := client.PlanExplain(req(sql), env)
				Expect(err).NotTo(HaveOccurred(), sql)
				head := strings.SplitN(p.SQL, "\n", 2)[0]
				Expect(strings.ToUpper(head)).NotTo(ContainSubstring("ANALYZE"), sql)
				Expect(head).To(MatchRegexp(`^EXPLAIN \((GENERIC_PLAN, )?SETTINGS, FORMAT TEXT\)$`), "only a fixed allowlist is ever spelled")
			}
		})

		It("sends one statement without its terminating semicolon, comments or surrounding space", func() {
			p, err := client.PlanExplain(req("  /* c */ SELECT 1 -- note\n ;; "), env)
			Expect(err).NotTo(HaveOccurred())
			Expect(p.Statement).To(Equal("SELECT 1"))
		})

		It("keeps semicolons that are inside strings, identifiers, comments and dollar quotes", func() {
			for _, sql := range []string{`SELECT ';'`, `SELECT ";"`, "SELECT /* ; */ 1", "SELECT $$;$$", "SELECT $t$;$t$", `SELECT E'\';'`} {
				p, err := client.PlanExplain(req(sql), env)
				Expect(err).NotTo(HaveOccurred(), sql)
				Expect(p.Statement).To(Equal(sql))
			}
		})

		DescribeTable("accepts every statement kind EXPLAIN plans",
			func(sql string) {
				_, err := client.PlanExplain(req(sql), env)
				Expect(err).NotTo(HaveOccurred())
			},
			Entry("select", "SELECT 1"),
			Entry("with", "WITH a AS (SELECT 1) SELECT * FROM a"),
			Entry("with, data-modifying", "WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d"),
			Entry("values", "VALUES (1), (2)"),
			Entry("table", "TABLE t"),
			Entry("insert", "INSERT INTO t VALUES (1)"),
			Entry("update", "UPDATE t SET a = 1"),
			Entry("delete", "DELETE FROM t"),
			Entry("merge", "MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN DELETE"),
			Entry("parenthesized", "(SELECT 1) UNION ALL (SELECT 2)"),
			Entry("lower case", "select 1"),
		)
	})

	Describe("refusals", func() {
		It("refuses nothing to explain", func() {
			for _, sql := range []string{"", "   \n\t", ";", "-- only a comment", "/* c */ ; ;"} {
				Expect(refusal(req(sql), env).Reason).To(Equal(client.RefuseEmpty), sql)
			}
		})

		It("refuses text the server hid, and says what to grant", func() {
			r := refusal(req(client.InsufficientPrivilegeText), env)
			Expect(r.Reason).To(Equal(client.RefuseHidden))
			Expect(r.Message).To(ContainSubstring("pg_read_all_stats"))
		})

		Describe("several statements", func() {
			DescribeTable("are refused whole, never trimmed to the first",
				func(sql string, count int) {
					r := refusal(req(sql), env)
					Expect(r.Reason).To(Equal(client.RefuseMultiple))
					Expect(r.Message).To(ContainSubstring("statements"))
				},
				Entry("the injection shape", "SELECT 1; CREATE TABLE explain_pwned()", 2),
				Entry("no space", "SELECT 1;DROP TABLE t", 2),
				Entry("second after a comment", "SELECT 1; -- x\nDELETE FROM t", 2),
				Entry("hidden behind a string that looks closed", "SELECT 'a'; DROP TABLE t; SELECT 'b'", 3),
				Entry("after a dollar quote", "SELECT $$x$$; DROP TABLE t", 2),
				Entry("after a block comment", "SELECT 1 /* ; */; DROP TABLE t", 2),
				Entry("three", "SELECT 1; SELECT 2; SELECT 3", 3),
				Entry("after a line comment ended by a lone CR", "SELECT 1 --\r; COMMIT; CREATE TABLE pwn_b(a int --\n)", 3),
				Entry("after a line comment ended by CRLF", "SELECT 1 --x\r\n; DROP TABLE t", 2),
			)

			It("sees the real boundary with backslash escapes when standard_conforming_strings is off", func() {
				env.StandardStrings = false
				// With backslash escaping, the string runs to the final quote: one statement.
				_, err := client.PlanExplain(req(`SELECT 'a\'; DROP TABLE t; --'`), env)
				Expect(err).NotTo(HaveOccurred())
				// The same text with standard strings is two statements.
				env.StandardStrings = true
				Expect(refusal(req(`SELECT 'a\'; DROP TABLE t; --'`), env).Reason).To(Equal(client.RefuseMultiple))
			})
		})

		Describe("cut-off text", func() {
			It("refuses text as long as track_activity_query_size allows, even if it looks clean", func() {
				sql := "SELECT 1" + strings.Repeat(" ", 1023-len("SELECT 1"))
				Expect(sql).To(HaveLen(1023))
				r := refusal(req(sql), env)
				Expect(r.Reason).To(Equal(client.RefuseTruncated))
				Expect(r.Message).To(And(ContainSubstring("track_activity_query_size"), ContainSubstring("1023")))
			})

			It("accepts a text one byte shorter than the limit allows", func() {
				_, err := client.PlanExplain(req("SELECT 1"+strings.Repeat(" ", 1022-len("SELECT 1"))), env)
				Expect(err).NotTo(HaveOccurred())
			})

			It("allows for a multi-byte character clipped at the limit, but only for non-ASCII text", func() {
				// 1021 bytes of ASCII plus a 4-byte character would be 1025; clipped at a
				// character boundary the stored text is 1021..1023 bytes.
				ascii := "SELECT '" + strings.Repeat("a", 1010) + "'"
				_, err := client.PlanExplain(req(ascii), env) // 1019 bytes
				Expect(err).NotTo(HaveOccurred())

				wide := "SELECT '" + strings.Repeat("a", 1009) + "é'" // 1020 bytes, non-ASCII
				Expect(len(wide)).To(Equal(1020))
				Expect(refusal(req(wide), env).Reason).To(Equal(client.RefuseTruncated))
			})

			It("does not apply to normalized statement text, which is never cut there", func() {
				r := req("SELECT 1" + strings.Repeat(" ", 2000))
				r.Source = client.FromStatements
				_, err := client.PlanExplain(r, env)
				Expect(err).NotTo(HaveOccurred())
			})

			DescribeTable("refuses text that ends inside something, whatever its length",
				func(sql string) {
					Expect(refusal(req(sql), env).Reason).To(Equal(client.RefuseTruncated))
				},
				Entry("string", "SELECT * FROM t WHERE name = 'abc"),
				Entry("identifier", `SELECT "abc`),
				Entry("block comment", "SELECT 1 /* abc"),
				Entry("dollar quote", "SELECT $$abc"),
				Entry("parenthesis", "SELECT * FROM t WHERE id IN (1, 2,"),
			)
		})

		It("refuses statements EXPLAIN cannot plan, naming the first word", func() {
			for sql, word := range map[string]string{
				"SET search_path = x":                    "SET",
				"EXPLAIN ANALYZE DELETE FROM t":          "EXPLAIN",
				"CREATE TABLE a (b int)":                 "CREATE",
				"DROP TABLE a":                           "DROP",
				"COMMIT":                                 "COMMIT",
				"VACUUM t":                               "VACUUM",
				"CALL p()":                               "CALL",
				"DO $$ BEGIN PERFORM 1; END $$":          "DO",
				"PREPARE x AS SELECT 1":                  "PREPARE",
				"'select 1'":                             "not a SQL keyword",
				"SELECT_ALL_THE_THINGS":                  "SELECT_ALL_THE_THINGS",
				"COPY t TO PROGRAM 'rm -rf /'":           "COPY",
				"ALTER SYSTEM SET work_mem = '1GB'":      "ALTER",
				"<insufficient privilege but not quite>": "not a SQL keyword",
			} {
				r := refusal(req(sql), env)
				Expect(r.Reason).To(Equal(client.RefuseKind), sql)
				Expect(r.Message).To(ContainSubstring(word), sql)
			}
		})

		Describe("other databases", func() {
			It("refuses a statement from another database, naming both", func() {
				r := refusal(client.ExplainRequest{SQL: "SELECT 1", Database: "billing"}, env)
				Expect(r.Reason).To(Equal(client.RefuseOtherDatabase))
				Expect(r.Message).To(And(ContainSubstring(`"billing"`), ContainSubstring(`"shop"`)))
			})

			It("refuses a statement whose database is unknown", func() {
				Expect(refusal(client.ExplainRequest{SQL: "SELECT 1"}, env).Reason).To(Equal(client.RefuseUnknownDatabase))
			})
		})

		Describe("parameterized statements", func() {
			It("on 14 and 15 explains that Postgres 16 is needed, with the server's version", func() {
				for _, v := range []int{140012, 150007} {
					env.ServerVersion = v
					r := refusal(req("SELECT * FROM t WHERE id = $1"), env)
					Expect(r.Reason).To(Equal(client.RefuseNeedsGeneric))
					Expect(r.Message).To(And(ContainSubstring("Postgres 16"), ContainSubstring(client.VersionString(v)), ContainSubstring("$1")))
				}
			})

			It("is not triggered by $1 inside strings, comments or dollar quotes", func() {
				env.ServerVersion = 140012
				for _, sql := range []string{"SELECT '$1'", "SELECT 1 -- $1", "SELECT 1 /* $1 */", "SELECT $$ $1 $$", `SELECT "$1"`, "SELECT a$1 FROM t"} {
					p, err := client.PlanExplain(req(sql), env)
					Expect(err).NotTo(HaveOccurred(), sql)
					Expect(p.Generic).To(BeFalse(), sql)
				}
			})
		})

		It("checks the cheapest facts first: an empty text is empty, not 'other database'", func() {
			Expect(refusal(client.ExplainRequest{Database: "billing"}, env).Reason).To(Equal(client.RefuseEmpty))
		})
	})

	Describe("a privileged role", func() {
		BeforeEach(func() { env.Privileged, env.Role = true, "postgres" })

		It("is refused until the person has confirmed, naming the role", func() {
			r := refusal(req("SELECT 1"), env)
			Expect(r.Reason).To(Equal(client.RefuseNeedsConfirmation))
			Expect(r.Message).To(ContainSubstring("postgres"))
			Expect(r.Message).To(ContainSubstring("arbitrary code"))
		})

		It("plans once the request carries the confirmation", func() {
			r := req("SELECT 1")
			r.ConfirmedRisk = true
			_, err := client.PlanExplain(r, env)
			Expect(err).NotTo(HaveOccurred())
		})

		It("still reports the other refusals first", func() {
			Expect(refusal(req("SELECT 1; SELECT 2"), env).Reason).To(Equal(client.RefuseMultiple))
		})
	})

	It("does not ask an unprivileged role to confirm", func() {
		_, err := client.PlanExplain(req("SELECT 1"), env)
		Expect(err).NotTo(HaveOccurred())
	})

	It("renders versions", func() {
		Expect(client.VersionString(160004)).To(Equal("16.4"))
		Expect(client.VersionString(140012)).To(Equal("14.12"))
		Expect(client.VersionString(180000)).To(Equal("18.0"))
	})
})
