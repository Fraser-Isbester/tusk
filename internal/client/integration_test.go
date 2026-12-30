package client_test

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/pgtest"
)

// These specs run every query tusk issues against a real server, with real
// client sessions producing the activity, transactions, and lock contention the
// views and rules engine depend on. Catalog SQL is the part of tusk most likely
// to regress silently (column order vs. Scan, version-specific columns, join
// predicates), and none of it is exercised by the unit tests.
var _ = Describe("DB against PostgreSQL", Label("integration"), Ordered, ContinueOnFailure, func() {
	var (
		ctx      context.Context
		tmp      *pgtest.TempDB
		database *client.DB
	)

	// dial opens an application session tagged with a unique app name so
	// assertions on cluster-wide views never match another test's backends.
	dial := func(app string) (*pgx.Conn, int) {
		conn, err := pgtest.Client(ctx, tmp.DSN, app)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
		return conn, int(conn.PgConn().PID())
	}

	exec := func(conn *pgx.Conn, sql string) {
		GinkgoHelper()
		_, err := conn.Exec(ctx, sql)
		Expect(err).NotTo(HaveOccurred())
	}

	activeQueries := func() ([]client.Query, error) { return database.GetActiveQueries(ctx) }
	locks := func() ([]client.Lock, error) { return database.GetLocks(ctx) }
	transactions := func() ([]client.Transaction, error) { return database.GetTransactions(ctx) }

	must := func(l []client.Lock, err error) []client.Lock {
		GinkgoHelper()
		Expect(err).NotTo(HaveOccurred())
		return l
	}

	drain := func(ch <-chan error) {
		for range ch {
		}
	}

	must2 := func(txns []client.Transaction, err error) []client.Transaction {
		GinkgoHelper()
		Expect(err).NotTo(HaveOccurred())
		return txns
	}

	// asRole opens a pool whose sessions run as role (SET ROLE at startup), so
	// privilege-dependent catalog output can be checked as an unprivileged user.
	asRole := func(role string) *client.DB {
		GinkgoHelper()
		d, err := client.New(tmp.DSN + "&options=-c%20role%3D" + role)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(d.Close)
		return d
	}

	preloadsPgss := func() bool {
		GinkgoHelper()
		var preload string
		Expect(database.Pool().QueryRow(ctx, "SELECT current_setting('shared_preload_libraries')").Scan(&preload)).To(Succeed())
		return slices.Contains(strings.Split(strings.ReplaceAll(preload, " ", ""), ","), "pg_stat_statements")
	}

	queryFor := func(pid int) client.Query {
		GinkgoHelper()
		qs, err := database.GetActiveQueries(ctx)
		Expect(err).NotTo(HaveOccurred())
		for _, q := range qs {
			if q.PID == pid {
				return q
			}
		}
		Fail("pid not found in active queries")
		return client.Query{}
	}

	BeforeAll(func() {
		ctx = context.Background()
		dsn, required := pgtest.Resolve()
		if dsn == "" {
			if required {
				Fail(pgtest.EnvDSN + " must be set when " + pgtest.EnvRequire + " is set")
			}
			Skip(pgtest.EnvDSN + " not set")
		}

		var err error
		tmp, err = pgtest.CreateDatabase(ctx, dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(tmp.Drop(context.Background())).To(Succeed()) })

		database, err = client.New(tmp.DSN)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(database.Close)

		// A short-lived session: a backend flushes its pending cumulative stats
		// (n_live_tup etc.) on exit, but only every ~10s while it sits idle.
		setup, err := pgtest.Client(ctx, tmp.DSN, "tusk_test_setup")
		Expect(err).NotTo(HaveOccurred())
		exec(setup, `
			CREATE TABLE accounts (id int PRIMARY KEY, balance int NOT NULL DEFAULT 0, note text);
			INSERT INTO accounts SELECT g, 100 FROM generate_series(1, 10) g;

			CREATE TABLE big (id int PRIMARY KEY, pad text);
			INSERT INTO big SELECT g, repeat('x', 200) FROM generate_series(1, 5000) g;

			-- Quoted, mixed-case, space-containing identifiers in a non-public
			-- schema: GetTableDetail builds a regclass from these.
			CREATE SCHEMA "Billing";
			CREATE TABLE "Billing"."Line Items" (
				order_id int,
				line_no  int,
				sku      text NOT NULL,
				qty      int DEFAULT 1,
				PRIMARY KEY (order_id, line_no)
			);
			CREATE INDEX line_items_sku_idx ON "Billing"."Line Items" (sku);
		`)
		Expect(setup.Close(ctx)).To(Succeed())
	})

	Describe("New", func() {
		It("rejects an unparseable connection string", func() {
			_, err := client.New("postgres://%zz")
			Expect(err).To(MatchError(ContainSubstring("parsing connection string")))
		})

		It("identifies itself and bounds every statement with a timeout", func() {
			var app, timeout string
			Expect(database.Pool().QueryRow(ctx,
				"SELECT current_setting('application_name'), current_setting('statement_timeout')",
			).Scan(&app, &timeout)).To(Succeed())
			Expect(app).To(Equal("tusk"))
			Expect(timeout).To(Equal("5s"))
		})
	})

	Describe("GetServerInfo", func() {
		It("reports version, a positive uptime, and max_connections", func() {
			info, err := database.GetServerInfo(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Version).To(HavePrefix("PostgreSQL"))
			Expect(info.Uptime).To(BeNumerically(">", 0))

			var maxConns int
			Expect(database.Pool().QueryRow(ctx, "SELECT current_setting('max_connections')::int").Scan(&maxConns)).To(Succeed())
			Expect(info.MaxConnections).To(Equal(maxConns))
		})
	})

	Describe("GetDatabaseStats", func() {
		It("returns counters for the current database with a ratio in [0,1]", func() {
			before, err := database.GetDatabaseStats(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(before.CacheHitRatio).To(And(BeNumerically(">=", 0), BeNumerically("<=", 1)))

			c, _ := dial(pgtest.UniqueName("stats"))
			exec(c, "BEGIN; SELECT count(*) FROM big; COMMIT")
			Expect(c.Close(ctx)).To(Succeed()) // exit flushes pending stats

			// Cumulative stats are flushed asynchronously (up to ~1s idle).
			Eventually(func() (int64, error) {
				s, err := database.GetDatabaseStats(ctx)
				if err != nil {
					return 0, err
				}
				return s.XactCommit, nil
			}).WithTimeout(10 * time.Second).Should(BeNumerically(">", before.XactCommit))
		})
	})

	Describe("GetActiveQueries", func() {
		It("reports a running query with timing, wait event, and sqlcommenter tags", func() {
			app := pgtest.UniqueName("aq")
			c, pid := dial(app)
			done := pgtest.Background(ctx, c,
				"SELECT pg_sleep(30) /*action='charge',controller='payments',framework='rails',route='/payments/charge'*/")
			DeferCleanup(func() { cancelPID(database, pid); <-done })

			Eventually(activeQueries).WithTimeout(10 * time.Second).Should(ContainElement(And(
				HaveField("PID", pid),
				HaveField("State", "active"),
				HaveField("WaitEvent", "PgSleep"),
			)))

			Eventually(func() time.Duration { return queryFor(pid).Duration }).
				WithTimeout(5 * time.Second).Should(BeNumerically(">", 100*time.Millisecond))

			q := queryFor(pid)
			Expect(q.App).To(Equal(app))
			Expect(q.Database).To(Equal(tmp.Name))
			Expect(q.BackendStart).NotTo(BeZero())
			Expect(q.QueryStart).To(BeTemporally(">=", q.BackendStart))
			Expect(q.QueryText).To(ContainSubstring("pg_sleep(30)"))
			Expect(q.BlockedBy).To(BeZero())
			Expect(q.Comment).To(Equal(client.SQLComment{
				Route: "/payments/charge", Controller: "payments", Action: "charge", Framework: "rails",
			}))
		})

		It("excludes the backend running the monitoring query itself", func() {
			qs, err := database.GetActiveQueries(ctx)
			Expect(err).NotTo(HaveOccurred())
			// GetActiveQueries is cluster-wide, and the rules and tuskd suites run
			// their own monitoring concurrently against their own databases. In
			// this suite's database, our backend is the only one running tusk's SQL.
			Expect(qs).NotTo(ContainElement(And(
				HaveField("Database", tmp.Name),
				HaveField("State", "active"),
				HaveField("QueryText", ContainSubstring("AS blocked_by")),
			)))
		})

		It("orders backends by query duration, longest first", func() {
			qs, err := database.GetActiveQueries(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(sort.SliceIsSorted(qs, func(i, j int) bool { return qs[i].Duration > qs[j].Duration })).To(BeTrue())
		})
	})

	Describe("lock contention on a table", func() {
		It("pairs the waiter with its blocker in GetLocks, GetActiveQueries, and GetTransactions", func() {
			holder, holderPID := dial(pgtest.UniqueName("holder"))
			waiterApp := pgtest.UniqueName("waiter")
			waiter, waiterPID := dial(waiterApp)

			exec(holder, "BEGIN; LOCK TABLE accounts IN ACCESS EXCLUSIVE MODE")
			done := pgtest.Background(ctx, waiter, "SELECT count(*) FROM accounts")

			Eventually(locks).WithTimeout(10 * time.Second).Should(ContainElement(And(
				HaveField("BlockedPID", waiterPID),
				HaveField("BlockingPID", holderPID),
				HaveField("BlockedApp", waiterApp),
				HaveField("LockType", "relation"),
				HaveField("Mode", "AccessShareLock"),
				HaveField("BlockedQuery", ContainSubstring("FROM accounts")),
				HaveField("BlockingQuery", ContainSubstring("LOCK TABLE")),
			)))

			// Lock rows carry the same backend identity the activity view reports.
			ls := must(locks())
			i := slices.IndexFunc(ls, func(l client.Lock) bool { return l.BlockedPID == waiterPID })
			Expect(i).To(BeNumerically(">=", 0))
			lock := ls[i]
			Expect(lock.BlockedID().Equal(queryFor(waiterPID).ID())).To(BeTrue())
			Expect(lock.BlockingID().Equal(queryFor(holderPID).ID())).To(BeTrue())
			Expect(lock.BlockedStart.IsZero()).To(BeFalse())

			w := queryFor(waiterPID)
			Expect(w.BlockedBy).To(Equal(holderPID))
			Expect(w.WaitEventType).To(Equal("Lock"))

			txns, err := database.GetTransactions(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(txns).To(ContainElement(And(
				HaveField("PID", holderPID),
				HaveField("State", "idle in transaction"),
				HaveField("LockCount", BeNumerically(">=", 1)),
			)))

			exec(holder, "ROLLBACK")
			Eventually(done).WithTimeout(5 * time.Second).Should(Receive(BeNil()))
			Eventually(locks).Should(Not(ContainElement(HaveField("BlockedPID", waiterPID))))
		})
	})

	Describe("lock contention on a row", func() {
		// Row-lock waits are on a transactionid lock. queryLocks and the
		// blocked_by subquery only compare database/relation/page/tuple, which
		// are all NULL for transactionid locks, and never compare the
		// transactionid itself or require the blocker's lock to be granted.
		// So every other open writing transaction is reported as a blocker.
		It("attributes the wait only to the transaction holding the row", func() {

			holder, holderPID := dial(pgtest.UniqueName("rowholder"))
			bystander, bystanderPID := dial(pgtest.UniqueName("bystander"))
			waiter, waiterPID := dial(pgtest.UniqueName("rowwaiter"))

			exec(holder, "BEGIN; UPDATE accounts SET balance = balance + 1 WHERE id = 1")
			// An unrelated writer: holds its own transactionid lock, blocks nobody.
			exec(bystander, "BEGIN; UPDATE accounts SET balance = balance + 1 WHERE id = 2")
			done := pgtest.Background(ctx, waiter, "UPDATE accounts SET balance = balance + 1 WHERE id = 1")
			DeferCleanup(func() {
				_, _ = holder.Exec(context.Background(), "ROLLBACK")
				_, _ = bystander.Exec(context.Background(), "ROLLBACK")
				<-done
			})

			Eventually(locks).WithTimeout(10 * time.Second).Should(ContainElement(And(
				HaveField("BlockedPID", waiterPID),
				HaveField("BlockingPID", holderPID),
			)))
			Expect(locks()).NotTo(ContainElement(And(
				HaveField("BlockedPID", waiterPID),
				HaveField("BlockingPID", bystanderPID),
			)))
			Expect(queryFor(waiterPID).BlockedBy).To(Equal(holderPID))
		})
	})

	Describe("GetTransactions", func() {
		It("reports an idle-in-transaction session with its age and start times", func() {
			c, pid := dial(pgtest.UniqueName("idletx"))
			exec(c, "BEGIN; SELECT * FROM accounts WHERE id = 3 FOR UPDATE")

			Eventually(transactions).WithTimeout(5 * time.Second).Should(ContainElement(And(
				HaveField("PID", pid),
				HaveField("State", "idle in transaction"),
				HaveField("QueryText", ContainSubstring("FOR UPDATE")),
				HaveField("LockCount", BeNumerically(">=", 1)),
				HaveField("XactDuration", BeNumerically(">", 0)),
			)))

			txns, err := database.GetTransactions(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(sort.SliceIsSorted(txns, func(i, j int) bool { return txns[i].XactStart.Before(txns[j].XactStart) })).To(BeTrue())
			for _, t := range txns {
				if t.PID == pid {
					Expect(t.BackendStart).NotTo(BeZero())
					Expect(t.XactStart).To(BeTemporally(">=", t.BackendStart))
				}
			}

			exec(c, "COMMIT")
			Eventually(transactions).Should(Not(ContainElement(HaveField("PID", pid))))
		})
	})

	Describe("CancelQueryByID and TerminateBackendByID", func() {
		It("cancels the running statement but leaves the session usable", func() {
			c, pid := dial(pgtest.UniqueName("cancel"))
			done := pgtest.Background(ctx, c, "SELECT pg_sleep(30)")
			Eventually(activeQueries).WithTimeout(5 * time.Second).Should(ContainElement(And(
				HaveField("PID", pid), HaveField("WaitEvent", "PgSleep"),
			)))
			q := queryFor(pid)

			Expect(database.CancelQueryByID(ctx, client.QueryTarget(q.ID(), q.QueryStart))).To(Succeed())

			var err error
			Eventually(done).WithTimeout(5 * time.Second).Should(Receive(&err))
			var pgErr *pgconn.PgError
			Expect(errors.As(err, &pgErr)).To(BeTrue())
			Expect(pgErr.Code).To(Equal("57014")) // query_canceled

			var one int
			Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed())
		})

		It("terminates the backend so it disappears from pg_stat_activity", func() {
			c, pid := dial(pgtest.UniqueName("terminate"))
			Eventually(activeQueries).Should(ContainElement(HaveField("PID", pid)))

			Expect(database.TerminateBackendByID(ctx, client.BackendTarget(queryFor(pid).ID()))).To(Succeed())

			Eventually(activeQueries).WithTimeout(5 * time.Second).Should(Not(ContainElement(HaveField("PID", pid))))
			_, err := c.Exec(ctx, "SELECT 1")
			Expect(err).To(HaveOccurred())
		})

		Describe("by identity", func() {
			It("round-trips the scanned backend_start exactly and cancels on a match", func() {
				c, pid := dial(pgtest.UniqueName("cancel_id"))
				done := pgtest.Background(ctx, c, "SELECT pg_sleep(30)")
				Eventually(activeQueries).WithTimeout(5 * time.Second).Should(ContainElement(And(
					HaveField("PID", pid), HaveField("WaitEvent", "PgSleep"),
				)))
				id := queryFor(pid).ID()

				Expect(database.CancelQueryByID(ctx, client.BackendTarget(id))).To(Succeed())

				var err error
				Eventually(done).WithTimeout(5 * time.Second).Should(Receive(&err))
				var pgErr *pgconn.PgError
				Expect(errors.As(err, &pgErr)).To(BeTrue())
				Expect(pgErr.Code).To(Equal("57014"))
			})

			It("terminates on a match", func() {
				c, pid := dial(pgtest.UniqueName("term_id"))
				Eventually(activeQueries).Should(ContainElement(HaveField("PID", pid)))

				Expect(database.TerminateBackendByID(ctx, client.BackendTarget(queryFor(pid).ID()))).To(Succeed())

				_, err := c.Exec(ctx, "SELECT 1")
				Expect(err).To(HaveOccurred())
			})

			It("signals nothing when the PID is live but backend_start differs", func() {
				c, pid := dial(pgtest.UniqueName("wrong_start"))
				done := pgtest.Background(ctx, c, "SELECT pg_sleep(30)")
				DeferCleanup(func() { cancelPID(database, pid); drain(done) })
				Eventually(activeQueries).WithTimeout(5 * time.Second).Should(ContainElement(And(
					HaveField("PID", pid), HaveField("WaitEvent", "PgSleep"),
				)))
				id := queryFor(pid).ID()
				// A microsecond off is a different backend: the match is exact.
				stale := client.BackendTarget(client.BackendID{PID: pid, BackendStart: id.BackendStart.Add(-time.Microsecond)})

				Expect(database.CancelQueryByID(ctx, stale)).To(MatchError(client.ErrBackendGone))
				Expect(database.TerminateBackendByID(ctx, stale)).To(MatchError(client.ErrBackendGone))

				// Still running and still connected.
				Consistently(done).WithTimeout(500 * time.Millisecond).ShouldNot(Receive())
				Expect(queryFor(pid).WaitEvent).To(Equal("PgSleep"))
			})

			It("pins a transaction-scoped target to that transaction", func() {
				c, pid := dial(pgtest.UniqueName("xact_scope"))
				exec(c, "BEGIN; SELECT 1")
				txnOf := func() client.Transaction {
					for _, t := range must2(transactions()) {
						if t.PID == pid {
							return t
						}
					}
					return client.Transaction{}
				}
				Eventually(func() int { return txnOf().PID }).Should(Equal(pid))
				t1 := txnOf()
				exec(c, "COMMIT; BEGIN; SELECT 2") // T2 on the same backend
				Eventually(func() time.Time { return txnOf().XactStart }).ShouldNot(Equal(t1.XactStart))

				stale := client.TransactionTarget(t1.ID(), t1.XactStart)
				Expect(database.TerminateBackendByID(ctx, stale)).To(MatchError(client.ErrBackendGone))
				var one int
				Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed()) // T2's session survives

				t2 := txnOf()
				Expect(database.TerminateBackendByID(ctx, client.TransactionTarget(t2.ID(), t2.XactStart))).To(Succeed())
			})

			It("pins a query-scoped target to that query", func() {
				c, pid := dial(pgtest.UniqueName("query_scope"))
				done := pgtest.Background(ctx, c, "SELECT pg_sleep(30)")
				DeferCleanup(func() { cancelPID(database, pid); drain(done) })
				Eventually(activeQueries).WithTimeout(5 * time.Second).Should(ContainElement(And(
					HaveField("PID", pid), HaveField("WaitEvent", "PgSleep"),
				)))
				q := queryFor(pid)

				Expect(database.CancelQueryByID(ctx, client.QueryTarget(q.ID(), q.QueryStart.Add(-time.Microsecond)))).
					To(MatchError(client.ErrBackendGone))
				Consistently(done).WithTimeout(500 * time.Millisecond).ShouldNot(Receive())

				Expect(database.CancelQueryByID(ctx, client.QueryTarget(q.ID(), q.QueryStart))).To(Succeed())
				Eventually(done).WithTimeout(5 * time.Second).Should(Receive())
			})

			It("treats an unknown start as unverifiable, without touching the database", func() {
				for _, target := range []client.Target{
					client.BackendTarget(client.BackendID{PID: 1}),
					client.BackendTarget(client.BackendID{PID: 1, BackendStart: time.Unix(0, 0)}),
					client.QueryTarget(client.BackendID{PID: 1, BackendStart: time.Now()}, time.Time{}),
				} {
					Expect(database.TerminateBackendByID(ctx, target)).To(MatchError(client.ErrIdentityUnknown))
				}
			})

			It("reports a backend that has exited as gone, not as a failed signal", func() {
				bogus := client.BackendTarget(client.BackendID{PID: 2147483000, BackendStart: time.Now()})
				err := database.TerminateBackendByID(ctx, bogus)
				Expect(err).To(MatchError(client.ErrBackendGone))
				Expect(err).NotTo(MatchError(ContainSubstring("returned false")))
			})
		})
	})

	Describe("a monitoring role without pg_read_all_stats", func() {
		// Postgres hides backend_start, xact_start and query_start of other
		// users' sessions from such a role: they come back NULL.
		var weak *client.DB

		BeforeAll(func() {
			dsn, err := tmp.CreateRole(ctx, "tusk_weak", "pg_signal_backend")
			Expect(err).NotTo(HaveOccurred())
			weak, err = client.New(dsn)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(weak.Close)
		})

		It("still lists queries, transactions and locks, with unknown starts", func() {
			holder, holderPID := dial(pgtest.UniqueName("weak_holder"))
			waiter, waiterPID := dial(pgtest.UniqueName("weak_waiter"))
			exec(holder, "BEGIN; LOCK TABLE accounts IN ACCESS EXCLUSIVE MODE")
			done := pgtest.Background(ctx, waiter, "SELECT count(*) FROM accounts")
			DeferCleanup(func() { exec(holder, "ROLLBACK"); drain(done) })

			Eventually(func() ([]client.Query, error) { return weak.GetActiveQueries(ctx) }).
				Should(ContainElement(And(HaveField("PID", waiterPID), HaveField("BackendStart", BeZero()))))

			_, err := weak.GetTransactions(ctx)
			Expect(err).NotTo(HaveOccurred())

			Eventually(func() ([]client.Lock, error) { return weak.GetLocks(ctx) }).WithTimeout(10 * time.Second).
				Should(ContainElement(And(
					HaveField("BlockedPID", waiterPID), HaveField("BlockedStart", BeZero()),
					HaveField("BlockingPID", holderPID), HaveField("BlockingStart", BeZero()),
				)))
		})

		It("refuses to signal on an unknown identity rather than reporting the backend gone", func() {
			c, pid := dial(pgtest.UniqueName("weak_victim"))
			var seen client.Query
			Eventually(func() bool {
				qs, err := weak.GetActiveQueries(ctx)
				Expect(err).NotTo(HaveOccurred())
				for _, q := range qs {
					if q.PID == pid {
						seen = q
						return true
					}
				}
				return false
			}).Should(BeTrue())

			err := weak.TerminateBackendByID(ctx, client.BackendTarget(seen.ID()))
			Expect(err).To(MatchError(client.ErrIdentityUnknown))
			var one int
			Expect(c.QueryRow(ctx, "SELECT 1").Scan(&one)).To(Succeed())
		})
	})

	Describe("GetConnections", func() {
		It("groups sessions by user, application, and state", func() {
			app := pgtest.UniqueName("pool")
			for range 3 {
				dial(app)
			}
			Eventually(func() ([]client.ConnectionGroup, error) { return database.GetConnections(ctx) }).
				Should(ContainElement(And(
					HaveField("App", app),
					HaveField("State", "idle"),
					HaveField("Count", 3),
				)))
		})
	})

	Describe("GetDatabases", func() {
		It("lists non-template databases with size and owner", func() {
			dbs, err := database.GetDatabases(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(dbs).To(ContainElement(And(
				HaveField("Name", tmp.Name),
				HaveField("Size", BeNumerically(">", 0)),
				HaveField("Owner", Not(BeEmpty())),
			)))
			Expect(dbs).NotTo(ContainElement(HaveField("Name", HavePrefix("template"))))
			Expect(sort.SliceIsSorted(dbs, func(i, j int) bool { return dbs[i].Size > dbs[j].Size })).To(BeTrue())
		})
	})

	Describe("GetDatabases for a role that cannot connect to every database", func() {
		It("reports an unmeasurable size as -1 instead of failing the list", func() {
			setup, _ := dial("tusk_test_setup")
			role := pgtest.UniqueName("tusk_dbrole")
			locked := pgtest.UniqueName("tusk_locked")
			exec(setup, "CREATE ROLE "+role+" NOLOGIN")
			exec(setup, "CREATE DATABASE "+locked+" TEMPLATE template0")
			exec(setup, "REVOKE CONNECT ON DATABASE "+locked+" FROM PUBLIC")
			DeferCleanup(func() {
				_, _ = setup.Exec(context.Background(), "DROP DATABASE IF EXISTS "+locked+" WITH (FORCE)")
				_, _ = setup.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
			})

			dbs, err := asRole(role).GetDatabases(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(dbs).To(ContainElement(And(HaveField("Name", locked), HaveField("Size", int64(-1)))))
			Expect(dbs).To(ContainElement(And(HaveField("Name", tmp.Name), HaveField("Size", BeNumerically(">", 0)))))
			Expect(dbs[len(dbs)-1].Name).To(Equal(locked), "unmeasured databases sort last")
		})
	})

	Describe("GetRoles", func() {
		It("maps role attributes and sorts by name", func() {
			role := pgtest.UniqueName("tusk_role")
			setup, _ := dial("tusk_test_setup")
			exec(setup, "CREATE ROLE "+role+" NOLOGIN CREATEDB CONNECTION LIMIT 7")
			DeferCleanup(func() { _, _ = setup.Exec(context.Background(), "DROP ROLE IF EXISTS "+role) })

			roles, err := database.GetRoles(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(roles).To(ContainElement(client.RoleInfo{
				Name: role, CanCreateDB: true, ConnLimit: 7,
			}))
			Expect(sort.SliceIsSorted(roles, func(i, j int) bool { return roles[i].Name < roles[j].Name })).To(BeTrue())
		})
	})

	Describe("GetTables", func() {
		It("lists user tables largest first with tuple counts", func() {
			tables, err := database.GetTables(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(tables).To(ContainElement(And(HaveField("Schema", "Billing"), HaveField("Name", "Line Items"))))
			Expect(sort.SliceIsSorted(tables, func(i, j int) bool { return tables[i].TotalSize > tables[j].TotalSize })).To(BeTrue())

			idx := func(name string) int {
				for i, t := range tables {
					if t.Schema == "public" && t.Name == name {
						return i
					}
				}
				return -1
			}
			Expect(idx("big")).To(BeNumerically(">=", 0))
			Expect(idx("big")).To(BeNumerically("<", idx("accounts")))

			Eventually(func() ([]client.TableInfo, error) { return database.GetTables(ctx) }).
				WithTimeout(10 * time.Second).Should(ContainElement(And(
				HaveField("Name", "big"),
				HaveField("LiveTuples", int64(5000)),
			)))
		})
	})

	Describe("GetIndexes", func() {
		It("lists user indexes with their table, ordered least-used first", func() {
			idxs, err := database.GetIndexes(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(idxs).To(ContainElement(And(
				HaveField("Schema", "Billing"),
				HaveField("Table", "Line Items"),
				HaveField("IndexName", "line_items_sku_idx"),
				HaveField("Size", BeNumerically(">", 0)),
			)))
			Expect(sort.SliceIsSorted(idxs, func(i, j int) bool { return idxs[i].Scans < idxs[j].Scans })).To(BeTrue())
		})
	})

	Describe("tables without any index", func() {
		// pg_stat_user_tables.idx_scan is NULL for a table with no indexes, and
		// both queries scan it into an int64. Unguarded, one index-less table
		// anywhere in the database made GetTables fail outright (the :tables
		// view rendered nothing), and GetTableDetail failed for that table.
		It("are listed and described", func() {
			setup, _ := dial("tusk_test_setup")
			exec(setup, "CREATE TABLE heap_only (x int)")
			DeferCleanup(func() { _, _ = setup.Exec(context.Background(), "DROP TABLE IF EXISTS heap_only") })

			tables, err := database.GetTables(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(tables).To(ContainElement(And(HaveField("Name", "heap_only"), HaveField("IdxScan", int64(0)))))

			td, err := database.GetTableDetail(ctx, "public", "heap_only")
			Expect(err).NotTo(HaveOccurred())
			Expect(td.Indexes).To(BeEmpty())
		})
	})

	Describe("GetTableDetail", func() {
		It("describes columns, primary key, and indexes of a quoted mixed-case table", func() {
			td, err := database.GetTableDetail(ctx, "Billing", "Line Items")
			Expect(err).NotTo(HaveOccurred())
			Expect(td.Schema).To(Equal("Billing"))
			Expect(td.Name).To(Equal("Line Items"))
			Expect(td.Columns).To(Equal([]client.ColumnInfo{
				{Name: "order_id", DataType: "integer", Nullable: false, IsPrimary: true},
				{Name: "line_no", DataType: "integer", Nullable: false, IsPrimary: true},
				{Name: "sku", DataType: "text", Nullable: false},
				{Name: "qty", DataType: "integer", Nullable: true, Default: "1"},
			}))

			names := make([]string, 0, len(td.Indexes))
			for _, i := range td.Indexes {
				Expect(i.Schema).To(Equal("Billing"))
				Expect(i.Table).To(Equal("Line Items"))
				names = append(names, i.IndexName)
			}
			Expect(names).To(ConsistOf("Line Items_pkey", "line_items_sku_idx"))
		})

		It("returns an error for a table that does not exist", func() {
			_, err := database.GetTableDetail(ctx, "public", "nope")
			Expect(err).To(MatchError(ContainSubstring("public.nope")))
		})
	})

	Describe("GetSlowQueries", func() {
		It("reports a missing extension, not an empty list, when pg_stat_statements is not installed", func() {
			qs, err := database.GetSlowQueries(ctx)
			var extErr *client.ExtensionError
			Expect(errors.As(err, &extErr)).To(BeTrue(), "got %v", err)
			Expect(extErr.Extension()).To(Equal("pg_stat_statements"))
			Expect(qs).To(BeEmpty())
		})

		It("reads pg_stat_statements when the extension is installed", func() {
			var preload string
			Expect(database.Pool().QueryRow(ctx, "SELECT current_setting('shared_preload_libraries')").Scan(&preload)).To(Succeed())
			if !slices.Contains(strings.Split(strings.ReplaceAll(preload, " ", ""), ","), "pg_stat_statements") {
				Skip("server not started with shared_preload_libraries=pg_stat_statements")
			}

			setup, _ := dial("tusk_test_setup")
			exec(setup, `CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
				CREATE TABLE slow_marker (id int PRIMARY KEY); INSERT INTO slow_marker VALUES (1)`)
			DeferCleanup(func() {
				_, _ = setup.Exec(context.Background(), "DROP EXTENSION IF EXISTS pg_stat_statements; DROP TABLE IF EXISTS slow_marker")
			})

			c, _ := dial(pgtest.UniqueName("slow"))
			// GetSlowQueries ranks cluster-wide, so the marker has to earn a top-50
			// spot on its own (1.5s total). Deliberately no pg_stat_statements_reset():
			// unfiltered it wipes every database's history on a shared server, and
			// scoped to this fresh database it would be a no-op.
			for range 3 {
				exec(c, "SELECT pg_sleep(0.5) FROM slow_marker")
			}

			Eventually(func() ([]client.SlowQuery, error) { return database.GetSlowQueries(ctx) }).
				WithTimeout(10 * time.Second).WithPolling(250 * time.Millisecond).Should(ContainElement(And(
				HaveField("Query", ContainSubstring("slow_marker")),
				HaveField("Calls", BeNumerically(">=", 3)),
				HaveField("QueryID", Not(BeZero())),
				HaveField("HitRatio()", And(BeNumerically(">=", 0), BeNumerically("<=", 1))),
			)))
		})
	})

	Describe("GetSlowQueries details", func() {
		BeforeEach(func() {
			if !preloadsPgss() {
				Skip("server not started with shared_preload_libraries=pg_stat_statements")
			}
			setup, _ := dial("tusk_test_setup")
			exec(setup, `CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
				CREATE TABLE IF NOT EXISTS slow_detail (id int PRIMARY KEY, pad text);
				INSERT INTO slow_detail SELECT g, repeat('x', 100) FROM generate_series(1, 200) g ON CONFLICT DO NOTHING`)
			DeferCleanup(func() {
				_, _ = setup.Exec(context.Background(), "DROP EXTENSION IF EXISTS pg_stat_statements; DROP TABLE IF EXISTS slow_detail")
			})
		})

		It("returns the full normalized text, not a 200 character prefix, with block counters", func() {
			c, _ := dial(pgtest.UniqueName("slowfull"))
			// A statement far longer than 200 characters, made slow enough to rank.
			cols := strings.Repeat("id + 1 AS c, ", 40) // 40 aliases: ~520 characters
			for range 3 {
				exec(c, "SELECT "+cols+"pg_sleep(0.5) FROM slow_detail WHERE id = 1")
			}

			var got client.SlowQuery
			Eventually(func() bool {
				qs, err := database.GetSlowQueries(ctx)
				Expect(err).NotTo(HaveOccurred())
				for _, q := range qs {
					if q.Database == tmp.Name && strings.Contains(q.Query, "FROM slow_detail WHERE id = $") && strings.HasPrefix(q.Query, "SELECT id + $") {
						got = q
						return true
					}
				}
				return false
			}).WithTimeout(10 * time.Second).WithPolling(250 * time.Millisecond).Should(BeTrue())

			Expect(len(got.Query)).To(BeNumerically(">", 400))
			Expect(got.Database).To(Equal(tmp.Name))
			Expect(got.User).NotTo(BeEmpty())
			Expect(got.Calls).To(BeNumerically(">=", 3))
			Expect(got.TotalTime).To(BeNumerically(">=", 1400))
			Expect(got.MeanTime).To(BeNumerically("~", got.TotalTime/float64(got.Calls), 1))
			Expect(got.SharedBlksHit + got.SharedBlksRead).To(BeNumerically(">", 0))
			Expect(got.Restricted()).To(BeFalse())
		})

		It("shows other users' statements as insufficient privilege without failing", func() {
			setup, _ := dial("tusk_test_setup")
			role := pgtest.UniqueName("tusk_pgss")
			exec(setup, "CREATE ROLE "+role+" NOLOGIN")
			DeferCleanup(func() { _, _ = setup.Exec(context.Background(), "DROP ROLE IF EXISTS "+role) })

			c, _ := dial(pgtest.UniqueName("slowpriv"))
			for range 3 {
				exec(c, "SELECT pg_sleep(0.5) FROM slow_detail WHERE id = 2")
			}

			// Unprivileged role: the rows exist, the text and maybe the query id are hidden.
			restricted := asRole(role)
			Eventually(func() ([]client.SlowQuery, error) { return restricted.GetSlowQueries(ctx) }).
				WithTimeout(10 * time.Second).WithPolling(250 * time.Millisecond).
				Should(ContainElement(And(
					HaveField("Query", client.InsufficientPrivilegeText),
					HaveField("Database", tmp.Name),
					HaveField("Calls", BeNumerically(">=", 3)),
				)))
			// pg_stat_statements records a statement under GetUserId(), the
			// effective role (SET ROLE included), and shows its text only to that
			// role, to superusers and to pg_read_all_stats members. So the role's
			// own statements, tusk's own monitoring queries among them, are
			// legitimately readable; whether they rank in the top 50 depends on
			// how much else the server has run (a fresh PG14 does, a busy PG16
			// does not). Everything recorded under another role must be hidden.
			qs, err := restricted.GetSlowQueries(ctx)
			Expect(err).NotTo(HaveOccurred())
			for _, q := range qs {
				if q.User != role {
					Expect(q.Restricted()).To(BeTrue(), "text of another user (%s) leaks: %q", q.User, q.Query)
				}
			}

			// Granted pg_read_all_stats, the same role sees the text.
			exec(setup, "GRANT pg_read_all_stats TO "+role)
			Eventually(func() ([]client.SlowQuery, error) { return asRole(role).GetSlowQueries(ctx) }).
				WithTimeout(10 * time.Second).WithPolling(250 * time.Millisecond).
				Should(ContainElement(HaveField("Query", ContainSubstring("slow_detail WHERE id = $"))))
		})

		It("falls back to total_time/mean_time for an extension older than 1.8 (SQLSTATE 42703)", func() {
			setup, _ := dial("tusk_test_setup")
			_, err := setup.Exec(ctx, "DROP EXTENSION pg_stat_statements")
			Expect(err).NotTo(HaveOccurred())
			if _, err := setup.Exec(ctx, "CREATE EXTENSION pg_stat_statements VERSION '1.7'"); err != nil {
				var pgErr *pgconn.PgError
				Expect(errors.As(err, &pgErr)).To(BeTrue())
				Skip("this server's pg_stat_statements has no 1.7 install path (SQLSTATE " + pgErr.Code + ")")
			}

			// Newer servers may install the old SQL but no longer ship the C
			// entry point behind it; that is not what this spec is about.
			if _, err := setup.Exec(ctx, "SELECT 1 FROM pg_stat_statements LIMIT 1"); err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code != "42703" {
					Skip("this server cannot run the 1.7 pg_stat_statements view (SQLSTATE " + pgErr.Code + ")")
				}
			}

			c, _ := dial(pgtest.UniqueName("slowold"))
			for range 3 {
				exec(c, "SELECT pg_sleep(0.5) FROM slow_detail WHERE id = 3")
			}

			Eventually(func() ([]client.SlowQuery, error) { return database.GetSlowQueries(ctx) }).
				WithTimeout(10 * time.Second).WithPolling(250 * time.Millisecond).
				Should(ContainElement(And(
					HaveField("Query", ContainSubstring("slow_detail WHERE id = $")),
					HaveField("TotalTime", BeNumerically(">=", 1400)),
				)))
		})
	})

	// What the TUI shows for a failure comes from the code the server really
	// sent, so these run against the live server (Postgres 14 through 18) and
	// assert on SQLSTATE and classification, never on message text.
	Describe("failures the TUI classifies", func() {
		sqlstate := func(err error) string {
			GinkgoHelper()
			var pgErr *pgconn.PgError
			Expect(errors.As(err, &pgErr)).To(BeTrue(), "not a PgError: %v", err)
			return pgErr.Code
		}

		It("reports insufficient privilege (42501) with the pg_monitor hint", func() {
			setup, _ := dial("tusk_test_setup")
			role := pgtest.UniqueName("nopriv")
			exec(setup, "CREATE ROLE "+role+" NOLOGIN")
			DeferCleanup(func() { _, _ = setup.Exec(context.Background(), "DROP ROLE IF EXISTS "+role) })

			c, _ := dial(pgtest.UniqueName("nopriv"))
			exec(c, "SET ROLE "+role)
			_, err := c.Exec(ctx, "SELECT * FROM accounts")

			Expect(sqlstate(err)).To(Equal("42501"))
			p := health.Classify(err)
			Expect(p.Kind).To(Equal(health.KindPermission))
			Expect(p.Message).To(ContainSubstring("pg_monitor"))
		})

		It("reports pg_stat_statements as unavailable when its view cannot be resolved (42P01)", func() {
			setup, _ := dial("tusk_test_setup")
			exec(setup, `CREATE SCHEMA tusk_ext_elsewhere; CREATE EXTENSION pg_stat_statements SCHEMA tusk_ext_elsewhere`)
			DeferCleanup(func() {
				_, _ = setup.Exec(context.Background(), "DROP SCHEMA IF EXISTS tusk_ext_elsewhere CASCADE")
			})

			_, err := database.GetSlowQueries(ctx)

			var extErr *client.ExtensionError
			Expect(errors.As(err, &extErr)).To(BeTrue(), "got %v", err)
			Expect(sqlstate(err)).To(Equal("42P01"))
			Expect(health.Classify(err).Kind).To(Equal(health.KindExtension))
		})

		It("reports a created but not preloaded pg_stat_statements as unavailable (55000)", func() {
			var preload string
			Expect(database.Pool().QueryRow(ctx, "SELECT current_setting('shared_preload_libraries')").Scan(&preload)).To(Succeed())
			if slices.Contains(strings.Split(strings.ReplaceAll(preload, " ", ""), ","), "pg_stat_statements") {
				Skip("server preloads pg_stat_statements; the not-loaded state cannot be reached")
			}
			setup, _ := dial("tusk_test_setup")
			exec(setup, "CREATE EXTENSION pg_stat_statements")
			DeferCleanup(func() { _, _ = setup.Exec(context.Background(), "DROP EXTENSION IF EXISTS pg_stat_statements") })

			_, err := database.GetSlowQueries(ctx)

			var extErr *client.ExtensionError
			Expect(errors.As(err, &extErr)).To(BeTrue(), "got %v", err)
			Expect(sqlstate(err)).To(Equal("55000"))
			Expect(health.Classify(err).Kind).To(Equal(health.KindExtension))
		})

		It("reports a connection killed by the server as a connection problem, and recovers", func() {
			pool, err := client.New(tmp.DSN)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(pool.Close)

			Expect(pool.GetServerInfo(ctx)).NotTo(BeNil()) // opens the pool's only connection
			held, err := pool.Pool().Acquire(ctx)
			Expect(err).NotTo(HaveOccurred())
			pid := held.Conn().PgConn().PID()
			held.Release()

			killer, _ := dial("tusk_test_setup")
			var killed bool
			Expect(killer.QueryRow(ctx, "SELECT pg_terminate_backend($1)", int32(pid)).Scan(&killed)).To(Succeed())
			Expect(killed).To(BeTrue())

			// The pool only learns the connection died when it next uses it.
			var got error
			Eventually(func() error { _, got = pool.GetServerInfo(ctx); return got }).Should(HaveOccurred())
			p := health.Classify(got)
			Expect(p.Kind).To(Equal(health.KindConnection), "got %v", got)

			Eventually(func() error { _, err := pool.GetServerInfo(ctx); return err }).Should(Succeed(), "the pool reconnects on its own")
		})
	})
})
