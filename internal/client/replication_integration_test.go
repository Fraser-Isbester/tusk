package client_test

import (
	"context"
	"errors"
	"os"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/pgtest"
)

// envStandbyDSN points the standby spec at a hot standby. CI has none (its
// Postgres is a lone primary), so that spec skips there.
const envStandbyDSN = "TUSK_TEST_STANDBY_DSN"

// Replication specs. Slots are cluster-wide and survive the test database, so
// each spec drops what it creates; a server that cannot create a slot (a
// wal_level below replica, no free max_replication_slots, a role without
// REPLICATION) makes them skip, never fail.
var _ = Describe("GetReplication against PostgreSQL", Label("integration"), Ordered, ContinueOnFailure, func() {
	var (
		ctx      context.Context
		tmp      *pgtest.TempDB
		database *client.DB
		version  int
	)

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

		Expect(database.Pool().QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version)).To(Succeed())
		var inRecovery bool
		Expect(database.Pool().QueryRow(ctx, "SELECT pg_is_in_recovery()").Scan(&inRecovery)).To(Succeed())
		if inRecovery {
			Skip("the server is a standby; these specs create slots and need a primary")
		}
	})

	// slot creates a physical slot that reserves WAL immediately and drops it
	// afterwards, or skips when the server does not let this role have one.
	slot := func(prefix string) string {
		GinkgoHelper()
		name := pgtest.UniqueName(prefix)
		conn, err := pgtest.Client(ctx, tmp.DSN, "tusk_test_repl")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
		if _, err := conn.Exec(ctx, "SELECT pg_create_physical_replication_slot($1, true)", name); err != nil {
			var pgErr *pgconn.PgError
			// 55000 object_not_in_prerequisite_state (wal_level), 53400
			// configuration_limit_exceeded (max_replication_slots), 42501
			// insufficient_privilege (no REPLICATION attribute).
			if errors.As(err, &pgErr) && slices.Contains([]string{"55000", "53400", "42501"}, pgErr.Code) {
				Skip("cannot create a replication slot here (SQLSTATE " + pgErr.Code + ")")
			}
			Expect(err).NotTo(HaveOccurred())
		}
		DeferCleanup(func() {
			_, _ = conn.Exec(context.Background(), "SELECT pg_drop_replication_slot($1)", name)
		})
		return name
	}

	find := func(slots []client.ReplicationSlot, name string) (client.ReplicationSlot, int) {
		GinkgoHelper()
		for i, s := range slots {
			if s.Name == name {
				return s, i
			}
		}
		Fail("slot " + name + " not listed")
		return client.ReplicationSlot{}, -1
	}

	writeWAL := func() {
		GinkgoHelper()
		conn, err := pgtest.Client(ctx, tmp.DSN, "tusk_test_repl")
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = conn.Close(ctx) }()
		for range 3 {
			_, err = conn.Exec(ctx, "CREATE TEMP TABLE IF NOT EXISTS w (v text); INSERT INTO w SELECT repeat('x', 1000) FROM generate_series(1, 2000); SELECT pg_switch_wal()")
			Expect(err).NotTo(HaveOccurred())
		}
	}

	It("reports no standby, replica or slot as an empty primary, not an error", func() {
		st, err := database.GetReplication(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(st.InRecovery).To(BeFalse())
		Expect(st.Standby).To(BeNil())
		// A shared server may have replicas or slots of its own; the point is
		// that a primary is a successful, possibly empty, answer.
		if len(st.Replicas) == 0 && len(st.Slots) == 0 {
			Expect(st.Empty()).To(BeTrue())
		}
	})

	It("lists an inactive physical slot with the WAL it retains", func() {
		name := slot("tusk_slot")
		before, err := database.GetReplicationSlots(ctx)
		Expect(err).NotTo(HaveOccurred())
		s0, _ := find(before, name)
		Expect(s0).To(And(
			HaveField("Type", "physical"),
			HaveField("Active", BeFalse()),
			HaveField("ActivePID", 0),
			HaveField("Temporary", BeFalse()),
			HaveField("Plugin", BeEmpty()),
			HaveField("Database", BeEmpty()),
			HaveField("WALStatus", Not(BeEmpty())),
			HaveField("RetainedBytes", Not(BeNil())),
		))
		Expect(*s0.RetainedBytes).To(BeNumerically(">=", 0))
		// inactive_since is a Postgres 17 column; older servers read as nil.
		if version < 170000 {
			Expect(s0.InactiveSince).To(BeNil())
		}
		Expect(s0.InvalidationReason).To(BeEmpty())

		writeWAL()
		after, err := database.GetReplicationSlots(ctx)
		Expect(err).NotTo(HaveOccurred())
		s1, _ := find(after, name)
		Expect(*s1.RetainedBytes).To(BeNumerically(">", *s0.RetainedBytes), "writing WAL grows what an inactive slot retains")
	})

	It("sorts slots by retained WAL, the largest first", func() {
		old := slot("tusk_old")
		writeWAL()
		// A new slot reserves from the oldest WAL still on disk, the same
		// place as the first, so move it up to where the server is now.
		fresh := slot("tusk_new")
		conn, err := pgtest.Client(ctx, tmp.DSN, "tusk_test_repl")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
		_, err = conn.Exec(ctx, "SELECT pg_replication_slot_advance($1, pg_current_wal_lsn())", fresh)
		Expect(err).NotTo(HaveOccurred())

		slots, err := database.GetReplicationSlots(ctx)
		Expect(err).NotTo(HaveOccurred())
		o, oi := find(slots, old)
		n, ni := find(slots, fresh)
		Expect(*o.RetainedBytes).To(BeNumerically(">", *n.RetainedBytes))
		Expect(oi).To(BeNumerically("<", ni))
	})

	It("reads a slot that retains nothing (no restart_lsn) as nil, not zero", func() {
		name := pgtest.UniqueName("tusk_noresv")
		conn, err := pgtest.Client(ctx, tmp.DSN, "tusk_test_repl")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close(context.Background()) })
		if _, err := conn.Exec(ctx, "SELECT pg_create_physical_replication_slot($1)", name); err != nil {
			Skip("cannot create a replication slot here")
		}
		DeferCleanup(func() { _, _ = conn.Exec(context.Background(), "SELECT pg_drop_replication_slot($1)", name) })

		slots, err := database.GetReplicationSlots(ctx)
		Expect(err).NotTo(HaveOccurred())
		s, _ := find(slots, name)
		Expect(s.RetainedBytes).To(BeNil())
		Expect(s.WALStatus).To(BeEmpty())
		Expect(s.SafeWALSize).To(BeNil())
	})

	It("includes the slot in GetReplication", func() {
		name := slot("tusk_slot")
		st, err := database.GetReplication(ctx)
		Expect(err).NotTo(HaveOccurred())
		find(st.Slots, name)
		Expect(st.Empty()).To(BeFalse())
	})

	Describe("a connected walsender", func() {
		// A replication-protocol connection is a walsender from the moment it
		// connects, before it asks for any WAL, so it shows up in
		// pg_stat_replication without a standby.
		walsender := func(app string) *pgconn.PgConn {
			GinkgoHelper()
			cfg, err := pgconn.ParseConfig(tmp.DSN)
			Expect(err).NotTo(HaveOccurred())
			cfg.RuntimeParams["replication"] = "true"
			cfg.RuntimeParams["application_name"] = app
			pc, err := pgconn.ConnectConfig(ctx, cfg)
			if err != nil {
				Skip("cannot open a replication connection here (role or pg_hba.conf)")
			}
			DeferCleanup(func() { _ = pc.Close(context.Background()) })
			_, err = pc.Exec(ctx, "IDENTIFY_SYSTEM").ReadAll()
			Expect(err).NotTo(HaveOccurred())
			return pc
		}

		replicaOf := func(d *client.DB, pid int) (client.ReplicaInfo, bool) {
			GinkgoHelper()
			st, err := d.GetReplication(ctx)
			Expect(err).NotTo(HaveOccurred())
			for _, r := range st.Replicas {
				if r.PID == pid {
					return r, true
				}
			}
			return client.ReplicaInfo{}, false
		}

		It("is listed with its application, state and no invented lag", func() {
			app := pgtest.UniqueName("tusk_wal")
			pc := walsender(app)
			r, ok := replicaOf(database, int(pc.PID()))
			Expect(ok).To(BeTrue())
			Expect(r.App).To(Equal(app))
			Expect(r.Hidden).To(BeFalse())
			Expect(r.State).NotTo(BeEmpty())
			Expect(r.SyncState).NotTo(BeEmpty())
			Expect(r.Start).NotTo(BeNil())
			// Nothing was streamed: the server reports NULL, which must not be zero.
			Expect(r.SentLagBytes).To(BeNil())
			Expect(r.ReplayLagBytes).To(BeNil())
			Expect(r.WriteLag).To(BeNil())
			Expect(r.ReplayLag).To(BeNil())
		})

		It("is hidden, not zero, to a role without pg_read_all_stats", func() {
			app := pgtest.UniqueName("tusk_wal")
			pc := walsender(app)

			setup, err := pgtest.Client(ctx, tmp.DSN, "tusk_test_repl")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { _ = setup.Close(context.Background()) })
			role := pgtest.UniqueName("tusk_replro")
			_, err = setup.Exec(ctx, "CREATE ROLE "+role+" NOLOGIN")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { _, _ = setup.Exec(context.Background(), "DROP ROLE IF EXISTS "+role) })

			limited, err := client.New(tmp.DSN + "&options=-c%20role%3D" + role)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(limited.Close)

			r, ok := replicaOf(limited, int(pc.PID()))
			Expect(ok).To(BeTrue())
			Expect(r.Hidden).To(BeTrue())
			Expect(r.State).To(BeEmpty())
			Expect(r.ClientAddr).To(BeEmpty())
			Expect(r.SyncState).To(BeEmpty())
			Expect(r.SentLagBytes).To(BeNil())
			Expect(r.ReplayLagBytes).To(BeNil())
			Expect(r.ReplayLag).To(BeNil())
		})
	})

	Describe("on a standby", func() {
		It("reports the receiver, replay position and pause state without touching pg_current_wal_lsn", func() {
			dsn := os.Getenv(envStandbyDSN)
			if dsn == "" {
				Skip(envStandbyDSN + " not set (needs a hot standby)")
			}
			sb, err := client.New(dsn)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(sb.Close)

			st, err := sb.GetReplication(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(st.InRecovery).To(BeTrue())
			Expect(st.Empty()).To(BeFalse())
			Expect(st.Standby).NotTo(BeNil())
			Expect(st.Standby.Pause).To(Equal(client.ReplayRunning))
			Expect(st.Standby.ReplayLSN).NotTo(BeEmpty())
			if st.Standby.HasReceiver && !st.Standby.ReceiverHidden {
				Expect(st.Standby.Status).NotTo(BeEmpty())
				Expect(st.Standby.GapBytes).NotTo(BeNil())
			}
		})
	})
})
