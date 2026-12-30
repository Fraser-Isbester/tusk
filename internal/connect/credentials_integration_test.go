package connect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/pgtest"
)

// forward relays TCP connections from a fresh local port to target, standing in
// for a kubectl/ssh tunnel so the tunneled code path (DSN pointing at
// 127.0.0.1:<port>) runs against the real server.
func forward(target string) (port int, stop func()) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			mu.Lock()
			conns = append(conns, c, up)
			mu.Unlock()
			go func() { _, _ = io.Copy(up, c); _ = up.Close() }()
			go func() { _, _ = io.Copy(c, up); _ = c.Close() }()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	}
}

// These specs prove the credential sources end to end. They need a server that
// enforces password authentication for the role they create; when it does not
// (trust auth) or the admin cannot create roles, the results would be
// meaningless, so they skip.
var _ = Describe("credential sources against PostgreSQL", Label("integration"), Ordered, func() {
	var (
		ctx        context.Context
		adminDSN   string
		admin      *pgx.Conn
		tmp        *pgtest.TempDB
		role       string
		pw         string
		serverHost string
		serverPort int
		sslmode    string
	)

	execAdmin := func(sql string) {
		GinkgoHelper()
		_, err := admin.Exec(ctx, sql)
		Expect(err).NotTo(HaveOccurred())
	}

	BeforeAll(func() {
		ctx = context.Background()
		var required bool
		adminDSN, required = pgtest.Resolve()
		if adminDSN == "" {
			if required {
				Fail(pgtest.EnvDSN + " must be set when " + pgtest.EnvRequire + " is set")
			}
			Skip(pgtest.EnvDSN + " not set")
		}

		var err error
		admin, err = pgx.Connect(ctx, adminDSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = admin.Close(context.Background()) })

		cc, err := pgx.ParseConfig(adminDSN)
		Expect(err).NotTo(HaveOccurred())
		serverHost, serverPort = cc.Host, int(cc.Port)
		if strings.HasPrefix(serverHost, "/") {
			unmet(required, "server reached over a unix socket; pgpass matching specs need TCP")
		}
		if u, err := url.Parse(adminDSN); err == nil {
			sslmode = u.Query().Get("sslmode")
		}

		role = pgtest.UniqueName("tusk_cred")
		pw = pgtest.UniqueName("pw")
		if _, err := admin.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", role, pw)); err != nil {
			unmet(required, "cannot create roles on the test server: "+err.Error())
		}
		DeferCleanup(func() {
			_, _ = admin.Exec(context.Background(), "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '"+role+"'")
			_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
		})

		// A wrong password must be refused; otherwise (trust auth) every
		// "connects without a password in the profile" result is vacuous.
		wrong := fmt.Sprintf("postgres://%s:definitely-wrong@%s/postgres?sslmode=%s", role, net.JoinHostPort(serverHost, fmt.Sprint(serverPort)), orDisable(sslmode))
		if conn, err := pgx.Connect(ctx, wrong); err == nil {
			_ = conn.Close(ctx)
			unmet(required, "server accepts wrong passwords (trust auth); credential specs would be vacuous")
		}

		tmp, err = pgtest.CreateDatabase(ctx, adminDSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tmp.Drop(context.Background())).To(Succeed()) })
	})

	var home string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		for _, k := range []string{"PGHOST", "PGPORT", "PGUSER", "PGPASSWORD", "PGDATABASE", "PGSSLMODE", "PGSERVICE", "PGSERVICEFILE", "DATABASE_URL"} {
			GinkgoT().Setenv(k, "")
		}
		GinkgoT().Setenv("PGPASSFILE", filepath.Join(home, ".pgpass"))
	})

	hostPort := func() string { return net.JoinHostPort(serverHost, fmt.Sprint(serverPort)) }

	// profile targets the throwaway database as the created role, with no password.
	profile := func() config.Profile {
		return config.Profile{Host: serverHost, Port: serverPort, User: role, Database: tmp.Name, SSLMode: orDisable(sslmode)}
	}

	tunneled := func(p config.Profile) (config.Profile, func()) {
		port, stop := forward(hostPort())
		p.Host, p.Port = "", 0
		p.Connect = &config.ConnectConfig{Via: "exec", LocalPort: port, Command: []string{"sleep", "60"}}
		return p, stop
	}

	// open builds a pool for p exactly as cmd/tusk and cmd/tuskd do.
	open := func(p config.Profile) (*client.DB, error) {
		GinkgoHelper()
		target, closer, err := Open(ctx, p)
		if err != nil {
			return nil, err
		}
		DeferCleanup(func() { _ = closer() })
		d, err := client.New(target.DSN, target.Options()...)
		if err != nil {
			return nil, err
		}
		DeferCleanup(d.Close)
		return d, nil
	}

	identity := func(d *client.DB) (user, database string, err error) {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		err = d.Pool().QueryRow(pctx, "SELECT current_user, current_database()").Scan(&user, &database)
		return user, database, err
	}

	writePgpass := func(lines ...string) {
		GinkgoHelper()
		Expect(os.WriteFile(filepath.Join(home, ".pgpass"), []byte(strings.Join(lines, "\n")+"\n"), 0o600)).To(Succeed())
	}

	Describe("pgpass", func() {
		It("authenticates a profile that carries no password", func() {
			writePgpass(fmt.Sprintf("%s:%d:%s:%s:%s", serverHost, serverPort, tmp.Name, role, pw))
			d, err := open(profile())
			Expect(err).NotTo(HaveOccurred())
			user, database, err := identity(d)
			Expect(err).NotTo(HaveOccurred())
			Expect([]string{user, database}).To(Equal([]string{role, tmp.Name}))
		})

		It("is what supplied the password: a wrong entry fails", func() {
			writePgpass(fmt.Sprintf("%s:%d:%s:%s:%s", serverHost, serverPort, tmp.Name, role, "not-the-password"))
			d, err := open(profile())
			Expect(err).NotTo(HaveOccurred())
			_, _, err = identity(d)
			Expect(err).To(BeAuthFailure())
		})

		It("reaches a tunneled profile through pgpass_host/pgpass_port", func() {
			writePgpass(fmt.Sprintf("db.logical.example:5433:%s:%s:%s", tmp.Name, role, pw))

			p, stop := tunneled(profile())
			DeferCleanup(stop)

			// Control: without pgpass_host the lookup uses 127.0.0.1:<port>,
			// which matches nothing.
			d, err := open(p)
			Expect(err).NotTo(HaveOccurred())
			_, _, err = identity(d)
			Expect(err).To(HaveOccurred())

			p.PgpassHost, p.PgpassPort = "db.logical.example", 5433
			d, err = open(p)
			Expect(err).NotTo(HaveOccurred())
			user, _, err := identity(d)
			Expect(err).NotTo(HaveOccurred())
			Expect(user).To(Equal(role))
		})
	})

	Describe("service file", func() {
		writeService := func(body string) {
			GinkgoHelper()
			path := filepath.Join(home, "pg_service.conf")
			Expect(os.WriteFile(path, []byte(body), 0o600)).To(Succeed())
			GinkgoT().Setenv("PGSERVICEFILE", path)
		}
		entry := func(extra string) string {
			s := fmt.Sprintf("[tuskcred]\nhost=%s\nport=%d\nuser=%s\ndbname=postgres\n", serverHost, serverPort, role)
			if sslmode != "" {
				s += "sslmode=" + sslmode + "\n"
			} else {
				s += "sslmode=disable\n"
			}
			return s + extra
		}

		It("supplies the whole identity; the password comes from pgpass", func() {
			writeService(entry(""))
			writePgpass(fmt.Sprintf("%s:%d:postgres:%s:%s", serverHost, serverPort, role, pw))
			d, err := open(config.Profile{Service: "tuskcred"})
			Expect(err).NotTo(HaveOccurred())
			user, database, err := identity(d)
			Expect(err).NotTo(HaveOccurred())
			Expect([]string{user, database}).To(Equal([]string{role, "postgres"}))
		})

		It("is overridden by profile fields", func() {
			writeService(entry(""))
			writePgpass(fmt.Sprintf("%s:%d:*:%s:%s", serverHost, serverPort, role, pw))
			d, err := open(config.Profile{Service: "tuskcred", Database: tmp.Name})
			Expect(err).NotTo(HaveOccurred())
			_, database, err := identity(d)
			Expect(err).NotTo(HaveOccurred())
			Expect(database).To(Equal(tmp.Name))
		})

		It("takes host and port from the tunnel, not the service", func() {
			// The service points nowhere; only the tunnel can make this connect.
			writeService(strings.Replace(entry(""), "host="+serverHost, "host=service.invalid", 1))
			writePgpass("*:*:*:" + role + ":" + pw)
			p, stop := tunneled(config.Profile{Service: "tuskcred"})
			DeferCleanup(stop)
			d, err := open(p)
			Expect(err).NotTo(HaveOccurred())
			user, _, err := identity(d)
			Expect(err).NotTo(HaveOccurred())
			Expect(user).To(Equal(role))
		})
	})

	Describe("password_command", func() {
		var pwFile string

		BeforeEach(func() {
			pwFile = filepath.Join(home, "token")
			Expect(os.WriteFile(pwFile, []byte(pw+"\n"), 0o600)).To(Succeed())
		})

		withCommand := func(p config.Profile) config.Profile {
			p.PasswordCommand = []string{"cat", pwFile}
			return p
		}

		It("authenticates a direct profile", func() {
			d, err := open(withCommand(profile()))
			Expect(err).NotTo(HaveOccurred())
			user, _, err := identity(d)
			Expect(err).NotTo(HaveOccurred())
			Expect(user).To(Equal(role))
		})

		It("authenticates a tunneled profile", func() {
			p, stop := tunneled(withCommand(profile()))
			DeferCleanup(stop)
			d, err := open(p)
			Expect(err).NotTo(HaveOccurred())
			user, _, err := identity(d)
			Expect(err).NotTo(HaveOccurred())
			Expect(user).To(Equal(role))
		})

		It("surfaces a failing command as the connection error, without a password in it", func() {
			p := profile()
			p.PasswordCommand = []string{"sh", "-c", "echo 'token endpoint down' >&2; exit 1"}
			d, err := open(p)
			Expect(err).NotTo(HaveOccurred())
			_, _, err = identity(d)
			Expect(err).To(MatchError(ContainSubstring("exited with status 1")))
			Expect(err.Error()).NotTo(ContainSubstring(pw))
		})

		It("picks up a rotated password on the pool's next new connection", func() {
			d, err := open(withCommand(profile()))
			Expect(err).NotTo(HaveOccurred())

			var oldPID int
			Expect(d.Pool().QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&oldPID)).To(Succeed())

			// The token "expires": the server now wants a new password and the
			// pool's live connection is gone, but the command still prints the old one.
			newPW := pgtest.UniqueName("rotated")
			execAdmin(fmt.Sprintf("ALTER ROLE %s PASSWORD '%s'", role, newPW))
			execAdmin(fmt.Sprintf("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '%s'", role))

			Eventually(func() error {
				_, _, err := identity(d)
				return err
			}, 10*time.Second, 100*time.Millisecond).Should(BeAuthFailure(),
				"the pool must redial and re-run the command, and the stale password must be refused")

			// The command now yields the new token; the same pool recovers.
			Expect(os.WriteFile(pwFile, []byte(newPW+"\n"), 0o600)).To(Succeed())
			Eventually(func() error {
				_, _, err := identity(d)
				return err
			}, 10*time.Second, 100*time.Millisecond).Should(Succeed())

			var newPID int
			Expect(d.Pool().QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&newPID)).To(Succeed())
			Expect(newPID).NotTo(Equal(oldPID), "a new physical connection was made")
		})
	})
})

// unmet reports a precondition the credential specs need but the test server
// lacks. Where the database is mandatory (CI) that is a failure, so a server
// that cannot prove anything cannot let the pipeline go green.
func unmet(required bool, msg string) {
	unmetWith(required, msg, Fail, Skip)
}

func unmetWith(required bool, msg string, fail, skip func(string, ...int)) {
	if required {
		fail(msg + " (" + pgtest.EnvRequire + " is set)")
		return
	}
	skip(msg)
}

// BeAuthFailure matches a server rejection of the password by SQLSTATE
// (invalid_password), not by message text.
func BeAuthFailure() types.GomegaMatcher {
	return WithTransform(func(err error) string {
		var pe *pgconn.PgError
		if errors.As(err, &pe) {
			return pe.Code
		}
		return ""
	}, Equal("28P01"))
}

func orDisable(sslmode string) string {
	if sslmode == "" {
		return "disable"
	}
	return sslmode
}
