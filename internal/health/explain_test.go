package health_test

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/health"
)

var _ = Describe("ClassifyPlan", func() {
	DescribeTable("classifies by SQLSTATE",
		func(code string, want health.Kind) {
			Expect(health.ClassifyPlan(&pgconn.PgError{Code: code, Message: "x"}).Kind).To(Equal(want))
		},
		Entry("insufficient_privilege", "42501", health.KindPermission),
		Entry("query_canceled", "57014", health.KindTimeout),
		Entry("lock_not_available", "55P03", health.KindTimeout),
		Entry("syntax_error", "42601", health.KindSyntax),
		Entry("feature_not_supported", "0A000", health.KindSyntax),
		Entry("undefined_table", "42P01", health.KindMissing),
		Entry("undefined_column", "42703", health.KindMissing),
		Entry("undefined_function", "42883", health.KindMissing),
		Entry("invalid_schema_name", "3F000", health.KindMissing),
		Entry("undefined_object", "42704", health.KindMissing),
		Entry("undefined_parameter", "42P02", health.KindParameter),
		Entry("indeterminate_datatype", "42P18", health.KindParameter),
		Entry("datatype_mismatch", "42804", health.KindParameter),
		Entry("read_only_sql_transaction", "25006", health.KindReadOnly),
		Entry("connection failure falls through to Classify", "08006", health.KindConnection),
		Entry("auth falls through to Classify", "28P01", health.KindAuth),
		Entry("an unknown code is other", "XX000", health.KindOther),
	)

	It("lets the code decide, not the message", func() {
		// Postgres translates messages; a misleading one must not change the kind.
		err := &pgconn.PgError{Code: "55P03", Message: "syntax error at or near \"permission denied\""}
		Expect(health.ClassifyPlan(err).Kind).To(Equal(health.KindTimeout))
		err = &pgconn.PgError{Code: "42601", Message: "canceling statement due to lock timeout"}
		Expect(health.ClassifyPlan(err).Kind).To(Equal(health.KindSyntax))
	})

	It("words 0A000 for every way it arises, not only for the kind of statement", func() {
		p := health.ClassifyPlan(&pgconn.PgError{Code: "0A000", Message: "x"})
		Expect(p.Message).To(Equal("the server does not support planning this statement here"))
	})

	It("sees through wrapping", func() {
		err := fmt.Errorf("explain: %w", &pgconn.PgError{Code: "42501"})
		Expect(health.ClassifyPlan(err).Kind).To(Equal(health.KindPermission))
	})

	It("falls back to the general classifier for non-Postgres errors", func() {
		Expect(health.ClassifyPlan(context.DeadlineExceeded).Kind).To(Equal(health.KindTimeout))
		Expect(health.ClassifyPlan(nil)).To(Equal(health.Problem{}))
	})

	It("never puts the raw statement or message in a classified problem", func() {
		p := health.ClassifyPlan(&pgconn.PgError{Code: "42P01", Message: `relation "secret_table" does not exist`})
		Expect(p.Message).NotTo(ContainSubstring("secret_table"))
	})

	It("names the new kinds", func() {
		Expect(health.KindSyntax.String()).To(Equal("syntax"))
		Expect(health.KindMissing.String()).To(Equal("missing"))
		Expect(health.KindParameter.String()).To(Equal("parameter"))
		Expect(health.KindReadOnly.String()).To(Equal("read-only"))
	})
})
