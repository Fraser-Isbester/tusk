package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/pgtest"
)

var _ = Describe("tusk rules test against PostgreSQL", Label("integration"), func() {
	It("reports a matching idle-in-transaction session without touching it", func() {
		dsn, required := pgtest.Resolve()
		if dsn == "" {
			if required {
				Fail(pgtest.EnvDSN + " must be set when " + pgtest.EnvRequire + " is set")
			}
			Skip(pgtest.EnvDSN + " not set")
		}
		ctx := context.Background()
		tmp, err := pgtest.CreateDatabase(ctx, dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tmp.Drop(context.Background())).To(Succeed()) })

		app := pgtest.UniqueName("rules_test_victim")
		victim, err := pgtest.Client(ctx, tmp.DSN, app)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = victim.Close(context.Background()) })
		_, err = victim.Exec(ctx, "CREATE TABLE keepalive (n int); BEGIN; INSERT INTO keepalive VALUES (1)")
		Expect(err).NotTo(HaveOccurred())
		pid := int(victim.PgConn().PID())

		observer, err := pgtest.Client(ctx, tmp.DSN, pgtest.UniqueName("rules_test_observer"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = observer.Close(context.Background()) })
		type backend struct {
			state  string
			xactAt time.Time
			start  time.Time
		}
		read := func() (backend, error) {
			var b backend
			err := observer.QueryRow(ctx,
				"SELECT state, xact_start, backend_start FROM pg_stat_activity WHERE pid = $1", pid).
				Scan(&b.state, &b.xactAt, &b.start)
			return b, err
		}
		before, err := read()
		Expect(err).NotTo(HaveOccurred())
		Expect(before.state).To(Equal("idle in transaction"))

		// A live terminate rule: if `rules test` could act, the victim would die.
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		cfgPath := filepath.Join(home, ".config", "tusk", "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(cfgPath), 0o750)).To(Succeed())
		cfg := "default_profile: it\nprofiles:\n  it:\n    url: \"" + tmp.DSN + "\"\n    rules:\n" +
			"      - name: kill-idle-in-txn\n        resource: transaction\n        action: terminate\n" +
			"        when: \"app == '" + app + "' && state == 'idle in transaction'\"\n"
		Expect(os.WriteFile(cfgPath, []byte(cfg), 0o600)).To(Succeed())

		cmd := newRulesCmd()
		var out, errb bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errb)
		cmd.SetArgs([]string{"test", "-P", "it", "--format", "json"})
		Expect(cmd.Execute()).To(Succeed(), errb.String())

		var report struct {
			OK    bool `json:"ok"`
			Rules []struct {
				Name    string `json:"name"`
				Status  string `json:"status"`
				Matches []struct {
					PID   int    `json:"pid"`
					App   string `json:"app"`
					State string `json:"state"`
				} `json:"matches"`
			} `json:"rules"`
		}
		Expect(json.Unmarshal(out.Bytes(), &report)).To(Succeed(), out.String())
		Expect(report.OK).To(BeTrue())
		Expect(report.Rules).To(HaveLen(1))
		Expect(report.Rules[0].Status).To(Equal("ok"))
		Expect(report.Rules[0].Matches).To(HaveLen(1))
		Expect(report.Rules[0].Matches[0].PID).To(Equal(pid))
		Expect(report.Rules[0].Matches[0].App).To(Equal(app))

		// Still the same backend, still idle in the same transaction...
		after, err := read()
		Expect(err).NotTo(HaveOccurred())
		Expect(after).To(Equal(before))
		// ...and the victim can keep using and then commit that transaction.
		_, err = victim.Exec(ctx, "INSERT INTO keepalive VALUES (2)")
		Expect(err).NotTo(HaveOccurred())
		_, err = victim.Exec(ctx, "COMMIT")
		Expect(err).NotTo(HaveOccurred())
		var n int
		Expect(observer.QueryRow(ctx, "SELECT count(*) FROM keepalive").Scan(&n)).To(Succeed())
		Expect(n).To(Equal(2))
	})
})
