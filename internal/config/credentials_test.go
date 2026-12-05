package config_test

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/config"
)

// legacyDSN is the pre-credential-sources builder, kept verbatim as the
// reference that existing profile shapes must still match.
func legacyDSN(p config.Profile, host string, port int) string {
	user := p.User
	if user == "" {
		user = "postgres"
	}
	db := p.Database
	if db == "" {
		db = "postgres"
	}
	sslmode := p.SSLMode
	if sslmode == "" {
		sslmode = "disable"
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.User(user),
		Host:     fmt.Sprintf("%s:%d", host, port),
		Path:     "/" + db,
		RawQuery: "sslmode=" + url.QueryEscape(sslmode),
	}
	if p.Password != "" {
		u.User = url.UserPassword(user, p.Password)
	}
	return u.String()
}

// isolateLibpqEnv clears every variable pgx reads so a developer's own
// environment cannot change the outcome.
func isolateLibpqEnv(home string) {
	GinkgoHelper()
	for _, k := range []string{
		"PGHOST", "PGPORT", "PGUSER", "PGPASSWORD", "PGDATABASE", "PGSSLMODE", "PGPASSFILE",
		"PGSERVICE", "PGSERVICEFILE", "PGSSLROOTCERT", "PGSSLCERT", "PGSSLKEY", "PGOPTIONS",
		"PGAPPNAME", "PGCONNECT_TIMEOUT", "PGTARGETSESSIONATTRS", "DATABASE_URL",
	} {
		GinkgoT().Setenv(k, "")
	}
	GinkgoT().Setenv("HOME", home)
}

func writeFile(path, body string, mode os.FileMode) {
	GinkgoHelper()
	Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
	Expect(os.WriteFile(path, []byte(body), mode)).To(Succeed())
	Expect(os.Chmod(path, mode)).To(Succeed())
}

var _ = Describe("existing profile shapes", func() {
	BeforeEach(func() { isolateLibpqEnv(GinkgoT().TempDir()) })

	// Field-based profiles without a service keep the historical defaults, so
	// DSN output must be byte-identical to the old builder and parse to the
	// same pgx config.
	DescribeTable("DSN is unchanged",
		func(p config.Profile) {
			for _, hp := range []struct {
				host string
				port int
			}{{"db.internal", 6543}, {"127.0.0.1", 41234}} {
				got := p.DSN(hp.host, hp.port)
				Expect(got).To(Equal(legacyDSN(p, hp.host, hp.port)))

				want, err := pgx.ParseConfig(legacyDSN(p, hp.host, hp.port))
				Expect(err).NotTo(HaveOccurred())
				have, err := pgx.ParseConfig(got)
				Expect(err).NotTo(HaveOccurred())
				Expect(have.Host).To(Equal(want.Host))
				Expect(have.Port).To(Equal(want.Port))
				Expect(have.User).To(Equal(want.User))
				Expect(have.Password).To(Equal(want.Password))
				Expect(have.Database).To(Equal(want.Database))
				Expect(have.RuntimeParams).To(Equal(want.RuntimeParams))
				Expect(have.TLSConfig == nil).To(Equal(want.TLSConfig == nil))
				Expect(have.Fallbacks).To(HaveLen(len(want.Fallbacks)))
			}
		},
		Entry("empty", config.Profile{}),
		Entry("user only", config.Profile{User: "monitor"}),
		Entry("full", config.Profile{User: "monitor", Password: "s3cret", Database: "app", SSLMode: "require"}),
		Entry("reserved characters", config.Profile{User: "team:svc", Password: "a/b?c#d%e", Database: "we ird"}), //nolint:gosec // test fixture
		Entry("verify-full", config.Profile{SSLMode: "verify-full", User: "u"}),
	)

	DescribeTable("ConnectionString keeps localhost/5432 defaults",
		func(p config.Profile, want string) {
			Expect(p.ConnectionString()).To(Equal(want))
		},
		Entry("empty", config.Profile{}, "postgres://postgres@localhost:5432/postgres?sslmode=disable"),
		Entry("explicit host and port", config.Profile{Host: "db", Port: 6000, User: "u", Database: "d"},
			"postgres://u@db:6000/d?sslmode=disable"),
		Entry("url is returned verbatim", config.Profile{URL: "postgres://u:p@h/db?application_name=x", User: "ignored"}, //nolint:gosec // test fixture
			"postgres://u:p@h/db?application_name=x"),
	)

	It("does not put a password into the DSN when the profile has none", func() {
		cc, err := pgx.ParseConfig(config.Profile{Host: "db", User: "u"}.ConnectionString())
		Expect(err).NotTo(HaveOccurred())
		Expect(cc.Password).To(BeEmpty())
	})

	It("still defaults the port to 5432 for profiles without a service", func() {
		home := GinkgoT().TempDir()
		isolateLibpqEnv(home)
		writeFile(filepath.Join(home, ".config", "tusk", "config.yaml"),
			"profiles:\n  a:\n    host: db\n  b:\n    service: svc\n", 0o600)
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Profiles["a"].Port).To(Equal(5432))
		Expect(cfg.Profiles["b"].Port).To(BeZero(), "a service may supply the port")
	})
})

// These specs pin down what pgx itself does with libpq's credential sources,
// since tusk's design (stay out of the way) depends on it.
var _ = Describe("pgx credential lookup", func() {
	var home string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		isolateLibpqEnv(home)
	})

	Describe("passfile", func() {
		BeforeEach(func() {
			writeFile(filepath.Join(home, ".pgpass"),
				"db.example.com:5432:app:monitor:from-pgpass\n*:*:*:*:wildcard\n", 0o600)
		})

		It("is read from ~/.pgpass when the DSN has no password", func() {
			cc, err := pgx.ParseConfig("postgres://monitor@db.example.com:5432/app")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Password).To(Equal("from-pgpass"))
		})

		It("is not consulted when the DSN carries a password", func() {
			cc, err := pgx.ParseConfig("postgres://monitor:explicit@db.example.com:5432/app")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Password).To(Equal("explicit"))
		})

		It("honors PGPASSFILE", func() {
			other := filepath.Join(GinkgoT().TempDir(), "elsewhere")
			writeFile(other, "db.example.com:5432:app:monitor:from-env-file\n", 0o600)
			GinkgoT().Setenv("PGPASSFILE", other)
			cc, err := pgx.ParseConfig("postgres://monitor@db.example.com:5432/app")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Password).To(Equal("from-env-file"))
		})

		It("yields to PGPASSWORD", func() {
			GinkgoT().Setenv("PGPASSWORD", "from-env")
			cc, err := pgx.ParseConfig("postgres://monitor@db.example.com:5432/app")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Password).To(Equal("from-env"))
		})

		It("matches on host:port, so a tunnel endpoint misses an entry for the real host", func() {
			cc, err := pgx.ParseConfig("postgres://monitor@127.0.0.1:41234/app?sslmode=disable")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Password).To(Equal("wildcard"), "only the wildcard line can match 127.0.0.1")

			writeFile(filepath.Join(home, ".pgpass"), "db.example.com:5432:app:monitor:from-pgpass\n", 0o600)
			cc, err = pgx.ParseConfig("postgres://monitor@127.0.0.1:41234/app?sslmode=disable")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Password).To(BeEmpty())
		})

		It("does not check the file's permissions (libpq does)", func() {
			writeFile(filepath.Join(home, ".pgpass"), "db.example.com:5432:app:monitor:loose\n", 0o666)
			cc, err := pgx.ParseConfig("postgres://monitor@db.example.com:5432/app")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Password).To(Equal("loose"))
		})
	})

	Describe("service file", func() {
		BeforeEach(func() {
			writeFile(filepath.Join(home, ".pg_service.conf"),
				"[prod]\nhost=svc.example.com\nport=6432\nuser=svcuser\ndbname=svcdb\nsslmode=require\n", 0o600)
		})

		It("supplies everything the DSN leaves out", func() {
			cc, err := pgx.ParseConfig("postgres:///?service=prod")
			Expect(err).NotTo(HaveOccurred())
			Expect([]any{cc.Host, cc.Port, cc.User, cc.Database}).To(Equal([]any{"svc.example.com", uint16(6432), "svcuser", "svcdb"}))
			Expect(cc.TLSConfig).NotTo(BeNil(), "sslmode=require from the service")
			Expect(cc.Fallbacks).To(BeEmpty())
		})

		It("is overridden by explicit DSN fields", func() {
			cc, err := pgx.ParseConfig("postgres://me@127.0.0.1:41234/mine?sslmode=disable&service=prod")
			Expect(err).NotTo(HaveOccurred())
			Expect([]any{cc.Host, cc.Port, cc.User, cc.Database}).To(Equal([]any{"127.0.0.1", uint16(41234), "me", "mine"}))
			Expect(cc.TLSConfig).To(BeNil())
		})

		It("overrides PGHOST-style variables (service > env, DSN > service)", func() {
			GinkgoT().Setenv("PGUSER", "envuser")
			cc, err := pgx.ParseConfig("postgres:///?service=prod")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.User).To(Equal("svcuser"))
		})

		It("is selected by PGSERVICE too", func() {
			GinkgoT().Setenv("PGSERVICE", "prod")
			cc, err := pgx.ParseConfig("")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Host).To(Equal("svc.example.com"))
		})

		It("honors PGSERVICEFILE", func() {
			other := filepath.Join(GinkgoT().TempDir(), "svc.conf")
			writeFile(other, "[prod]\nhost=other.example.com\n", 0o600)
			GinkgoT().Setenv("PGSERVICEFILE", other)
			cc, err := pgx.ParseConfig("postgres:///?service=prod")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Host).To(Equal("other.example.com"))
		})

		It("fails for an unknown service", func() {
			_, err := pgx.ParseConfig("postgres:///?service=nope")
			Expect(err).To(HaveOccurred())
		})

		It("feeds the passfile lookup with the service's identity", func() {
			writeFile(filepath.Join(home, ".pgpass"), "svc.example.com:6432:svcdb:svcuser:svc-pass\n", 0o600)
			cc, err := pgx.ParseConfig("postgres:///?service=prod")
			Expect(err).NotTo(HaveOccurred())
			Expect(cc.Password).To(Equal("svc-pass"))
		})
	})
})

var _ = Describe("Profile with a service", func() {
	var home string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		isolateLibpqEnv(home)
		writeFile(filepath.Join(home, ".pg_service.conf"),
			"[prod]\nhost=svc.example.com\nport=6432\nuser=svcuser\ndbname=svcdb\nsslmode=require\n", 0o600)
	})

	parse := func(dsn string) *pgx.ConnConfig {
		GinkgoHelper()
		cc, err := pgx.ParseConfig(dsn)
		Expect(err).NotTo(HaveOccurred(), dsn)
		return cc
	}

	It("leaves host, port, user, database and sslmode to the service", func() {
		cc := parse(config.Profile{Service: "prod"}.ConnectionString())
		Expect([]any{cc.Host, cc.Port, cc.User, cc.Database}).To(Equal([]any{"svc.example.com", uint16(6432), "svcuser", "svcdb"}))
		Expect(cc.TLSConfig).NotTo(BeNil())
	})

	It("lets profile fields override the service", func() {
		cc := parse(config.Profile{Service: "prod", Host: "h2", Port: 7000, User: "u2", Database: "d2", SSLMode: "disable"}.ConnectionString())
		Expect([]any{cc.Host, cc.Port, cc.User, cc.Database}).To(Equal([]any{"h2", uint16(7000), "u2", "d2"}))
		Expect(cc.TLSConfig).To(BeNil())
	})

	It("takes host and port from the tunnel but keeps the service's identity", func() {
		cc := parse(config.Profile{Service: "prod"}.DSN("127.0.0.1", 41234))
		Expect([]any{cc.Host, cc.Port, cc.User, cc.Database}).To(Equal([]any{"127.0.0.1", uint16(41234), "svcuser", "svcdb"}))
		Expect(cc.TLSConfig).NotTo(BeNil(), "service sslmode survives; tunnel does not force disable")
	})

	It("keeps an explicit password and drops none", func() {
		cc := parse(config.Profile{Service: "prod", Password: "p@ss"}.ConnectionString())
		Expect(cc.Password).To(Equal("p@ss"))
	})

	It("escapes the service name", func() {
		Expect(config.Profile{Service: "a b&c"}.ConnectionString()).To(ContainSubstring("service=a+b%26c"))
	})
})

var _ = Describe("Profile.Validate", func() {
	timeout := 5 * time.Second
	tunnel := &config.ConnectConfig{Via: "exec", Command: []string{"x"}}

	DescribeTable("rejects ambiguous profiles and names the profile",
		func(p config.Profile, want string) {
			err := p.Validate("prod")
			Expect(err).To(MatchError(ContainSubstring(`profile "prod"`)))
			Expect(err).To(MatchError(ContainSubstring(want)))
		},
		Entry("command + password",
			config.Profile{PasswordCommand: []string{"x"}, Password: "p"}, "mutually exclusive"),
		Entry("command + url password",
			config.Profile{PasswordCommand: []string{"x"}, URL: "postgres://u:p@h/db"}, "embedded in url"), //nolint:gosec // test fixture
		Entry("command + url ?password=",
			config.Profile{PasswordCommand: []string{"x"}, URL: "postgres://u@h/db?password=p"}, "embedded in url"),
		Entry("command + keyword/value password",
			config.Profile{PasswordCommand: []string{"x"}, URL: "host=h user=u password=p"}, "embedded in url"),
		Entry("empty program", config.Profile{PasswordCommand: []string{""}}, "program name"),
		Entry("negative timeout", config.Profile{PasswordCommandTimeout: -timeout}, "negative"),
		Entry("service + url", config.Profile{Service: "s", URL: "postgres://h/db"}, "service and url"),
		Entry("pgpass_host on a direct profile", config.Profile{PgpassHost: "h"}, "tunneled"),
		Entry("pgpass_port without host", config.Profile{PgpassPort: 5432, Connect: tunnel}, "requires pgpass_host"),
	)

	DescribeTable("accepts valid profiles",
		func(p config.Profile) { Expect(p.Validate("ok")).To(Succeed()) },
		Entry("command with url sans password", config.Profile{PasswordCommand: []string{"aws"}, URL: "postgres://u@h/db"}),
		Entry("command with fields", config.Profile{PasswordCommand: []string{"aws"}, User: "u", PasswordCommandTimeout: timeout}),
		Entry("service with fields", config.Profile{Service: "s", User: "u", Password: "p"}),
		Entry("tunnel with pgpass_host", config.Profile{PgpassHost: "db.internal", PgpassPort: 5432, Connect: tunnel}),
		Entry("url with a colon but no password", config.Profile{PasswordCommand: []string{"x"}, URL: "postgres://u@h:5432/db"}),
		Entry("empty", config.Profile{}),
	)

	It("is enforced by ResolveProfile and names the profile", func() {
		cfg := &config.Config{Profiles: map[string]config.Profile{
			"bad": {PasswordCommand: []string{"x"}, Password: "p"},
		}}
		_, err := cfg.ResolveProfile("bad")
		Expect(err).To(MatchError(ContainSubstring(`profile "bad"`)))
	})

	It("parses the new fields from YAML", func() {
		home := GinkgoT().TempDir()
		isolateLibpqEnv(home)
		writeFile(filepath.Join(home, ".config", "tusk", "config.yaml"), `
profiles:
  rds:
    host: db.internal
    user: iam_user
    password_command: ["aws", "rds", "generate-db-auth-token", "--hostname", "db.internal"]
    password_command_timeout: 20s
  tun:
    service: svc
    pgpass_host: db.internal
    pgpass_port: 6432
    connect: {via: exec, command: ["x"]}
`, 0o600)
		cfg, err := config.Load()
		Expect(err).NotTo(HaveOccurred())
		rds, err := cfg.ResolveProfile("rds")
		Expect(err).NotTo(HaveOccurred())
		Expect(rds.PasswordCommand).To(Equal([]string{"aws", "rds", "generate-db-auth-token", "--hostname", "db.internal"}))
		Expect(rds.PasswordCommandTimeout).To(Equal(20 * time.Second))
		tun, err := cfg.ResolveProfile("tun")
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{tun.Service, tun.PgpassHost, tun.PgpassPort}).To(Equal([]any{"svc", "db.internal", 6432}))
	})
})

var _ = Describe("Profile formatting", func() {
	It("never prints the password or an embedded URL credential", func() {
		p := config.Profile{Password: "hunter2", URL: "postgres://u:hunter2@h/db", User: "u"} //nolint:gosec // test fixture
		for _, s := range []string{
			fmt.Sprintf("%v", p), fmt.Sprintf("%+v", p), fmt.Sprintf("%s", p), fmt.Sprintf("%#v", p), //nolint:staticcheck // exercising %s
			fmt.Sprintf("%v", &p), fmt.Errorf("boom: %v", p).Error(),
		} {
			Expect(s).NotTo(ContainSubstring("hunter2"))
		}
	})
})

var _ = Describe("CheckExecutableConfig", func() {
	var cfgPath string

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX modes only")
		}
		home := GinkgoT().TempDir()
		isolateLibpqEnv(home)
		cfgPath = filepath.Join(home, ".config", "tusk", "config.yaml")
	})

	It("passes when there is no config file", func() {
		Expect(config.CheckExecutableConfig()).To(Succeed())
	})

	DescribeTable("by mode",
		func(mode os.FileMode, refuse bool) {
			writeFile(cfgPath, "profiles: {}\n", mode)
			err := config.CheckExecutableConfig()
			if !refuse {
				Expect(err).NotTo(HaveOccurred())
				return
			}
			Expect(err).To(MatchError(config.ErrConfigWritable))
			Expect(err).To(MatchError(ContainSubstring(cfgPath)))
			Expect(err).To(MatchError(ContainSubstring("chmod go-w")))
		},
		Entry("0600", os.FileMode(0o600), false),
		Entry("0644 (readable is fine)", os.FileMode(0o644), false),
		Entry("0620 group-writable", os.FileMode(0o620), true),
		Entry("0602 world-writable", os.FileMode(0o602), true),
		Entry("0666", os.FileMode(0o666), true),
	)
})
