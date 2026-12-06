package health_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/health"
)

type extErr struct{ name string }

func (e extErr) Error() string     { return "extension " + e.name }
func (e extErr) Extension() string { return e.name }

// Classification keys on error types and SQLSTATE codes. Every PgError below
// carries a deliberately misleading message to prove the text is never read.
var _ = Describe("Classify", func() {
	pg := func(code string) error {
		return fmt.Errorf("querying: %w", &pgconn.PgError{Code: code, Message: "something unrelated"})
	}

	It("returns the zero Problem for nil", func() {
		Expect(health.Classify(nil)).To(Equal(health.Problem{}))
	})

	DescribeTable("SQLSTATE codes",
		func(code string, kind health.Kind, hint string) {
			p := health.Classify(pg(code))
			Expect(p.Kind).To(Equal(kind))
			Expect(p.Message).To(ContainSubstring(hint))
		},
		Entry("42501 insufficient_privilege", "42501", health.KindPermission, "pg_monitor"),
		Entry("42501 also names pg_read_all_stats", "42501", health.KindPermission, "pg_read_all_stats"),
		Entry("28P01 invalid_password", "28P01", health.KindAuth, "authentication"),
		Entry("28000 invalid_authorization_specification", "28000", health.KindAuth, "authentication"),
		Entry("57P01 admin_shutdown", "57P01", health.KindConnection, "connection lost"),
		Entry("57P02 crash_shutdown", "57P02", health.KindConnection, "connection lost"),
		Entry("57P03 cannot_connect_now", "57P03", health.KindConnection, "connection lost"),
		Entry("08006 connection_failure", "08006", health.KindConnection, "connection lost"),
		Entry("53300 too_many_connections", "53300", health.KindConnection, "connection lost"),
		Entry("57014 query_canceled", "57014", health.KindTimeout, "statement_timeout"),
	)

	It("shows an unrecognized SQLSTATE as the raw error", func() {
		p := health.Classify(pg("23505"))
		Expect(p.Kind).To(Equal(health.KindOther))
		Expect(p.Message).To(ContainSubstring("something unrelated"))
	})

	It("does not turn 42P01 or 55000 into a missing extension on its own", func() {
		// Only the db layer knows the failing relation is pg_stat_statements.
		Expect(health.Classify(pg("42P01")).Kind).To(Equal(health.KindOther))
		Expect(health.Classify(pg("55000")).Kind).To(Equal(health.KindOther))
	})

	It("classifies an ExtensionError by its name, through wrapping", func() {
		p := health.Classify(fmt.Errorf("slow queries: %w", extErr{"pg_stat_statements"}))
		Expect(p.Kind).To(Equal(health.KindExtension))
		Expect(p.Message).To(And(
			ContainSubstring("pg_stat_statements"),
			ContainSubstring("shared_preload_libraries"),
			ContainSubstring("CREATE EXTENSION"),
		))
	})

	Describe("connectivity", func() {
		It("recognizes a refused connection", func() {
			dial := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
			p := health.Classify(fmt.Errorf("querying: %w", dial))
			Expect(p.Kind).To(Equal(health.KindConnection))
			Expect(p.Message).To(ContainSubstring("refused"))
		})

		DescribeTable("lost connections",
			func(err error) {
				p := health.Classify(fmt.Errorf("querying: %w", err))
				Expect(p.Kind).To(Equal(health.KindConnection))
				Expect(p.Kind.Connectivity()).To(BeTrue())
				Expect(p.Message).To(ContainSubstring("connection lost"))
			},
			Entry("EOF", io.EOF),
			Entry("unexpected EOF", io.ErrUnexpectedEOF),
			Entry("closed network connection", net.ErrClosed),
			Entry("pgconn conn closed", pgconn.ErrConnClosed),
			Entry("connection reset", os.NewSyscallError("read", syscall.ECONNRESET)),
			Entry("broken pipe", os.NewSyscallError("write", syscall.EPIPE)),
			Entry("DNS failure", &net.DNSError{Err: "no such host", Name: "db.invalid", IsNotFound: true}),
			Entry("write on a dead socket", &net.OpError{Op: "write", Net: "tcp", Err: errors.New("boom")}),
		)

		It("classifies context deadlines and network timeouts as timeouts", func() {
			for _, err := range []error{
				context.DeadlineExceeded,
				fmt.Errorf("querying: %w", context.DeadlineExceeded),
				&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded},
			} {
				p := health.Classify(err)
				Expect(p.Kind).To(Equal(health.KindTimeout), "%v", err)
				Expect(p.Kind.Connectivity()).To(BeTrue())
				Expect(p.Message).To(ContainSubstring("timed out"))
			}
		})

		It("does not treat permission or auth failures as connectivity", func() {
			Expect(health.KindPermission.Connectivity()).To(BeFalse())
			Expect(health.KindAuth.Connectivity()).To(BeFalse())
			Expect(health.KindExtension.Connectivity()).To(BeFalse())
		})
	})

	Describe("unknown errors", func() {
		It("shows the raw error on one line", func() {
			p := health.Classify(errors.New("first line\n\tsecond   line"))
			Expect(p.Kind).To(Equal(health.KindOther))
			Expect(p.Message).To(Equal("first line second line"))
		})

		It("truncates long errors with an ellipsis", func() {
			p := health.Classify(errors.New(strings.Repeat("x", 500)))
			Expect([]rune(p.Message)).To(HaveLen(health.MaxRawLen))
			Expect(p.Message).To(HaveSuffix("..."))
		})

		It("truncates on rune boundaries", func() {
			p := health.Classify(errors.New(strings.Repeat("é", 500)))
			Expect([]rune(p.Message)).To(HaveLen(health.MaxRawLen))
		})
	})

	Describe("credentials", func() {
		DescribeTable("never survive into a surfaced message",
			func(raw string) {
				p := health.Classify(errors.New(raw))
				Expect(p.Message).NotTo(ContainSubstring("hunter2"))
				Expect(p.Message).NotTo(ContainSubstring("s3cr3t pass"))
			},
			Entry("keyword DSN", "bad dsn: host=db user=u password=hunter2 dbname=x"),
			Entry("quoted keyword DSN", "bad dsn: host=db password='s3cr3t pass' dbname=x"),
			Entry("URL userinfo", "parse postgres://tusk:hunter2@db.internal:5432/app: invalid port"),
			Entry("mixed case keyword", "PASSWORD = hunter2"),
		)

		It("keeps the rest of the message readable", func() {
			Expect(health.Redact("postgres://tusk:hunter2@db:5432/app")).To(Equal("postgres://tusk:***@db:5432/app"))
			Expect(health.Redact("host=db password=hunter2 dbname=x")).To(Equal("host=db password=*** dbname=x"))
		})

		It("does not surface the password of a real pgx connect error", func() {
			cfg, err := pgconn.ParseConfig("postgres://tusk:hunter2@127.0.0.1:1/app?sslmode=disable&connect_timeout=1")
			Expect(err).NotTo(HaveOccurred())
			_, err = pgconn.ConnectConfig(context.Background(), cfg)
			Expect(err).To(HaveOccurred())
			Expect(health.Classify(err).Message).NotTo(ContainSubstring("hunter2"))
			Expect(health.Classify(err).Kind).To(Equal(health.KindConnection))
		})
	})
})
