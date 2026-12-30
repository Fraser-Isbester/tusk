package client_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
)

func i64p(n int64) *int64 { return &n }

var _ = Describe("maintenance arithmetic", func() {
	Describe("MaintenanceJob.Percent", func() {
		DescribeTable("scans as a share of the blocks",
			func(done, total *int64, want float64, ok bool) {
				got, gotOK := client.MaintenanceJob{BlocksDone: done, BlocksTotal: total}.Percent()
				Expect(gotOK).To(Equal(ok))
				Expect(got).To(BeNumerically("~", want, 0.001))
			},
			Entry("halfway", i64p(50), i64p(100), 50.0, true),
			Entry("not started", i64p(0), i64p(100), 0.0, true),
			Entry("finished", i64p(100), i64p(100), 100.0, true),
			Entry("a counter that ran past the total is capped", i64p(120), i64p(100), 100.0, true),
			Entry("a phase with no block count (an index build's tuple phases)", i64p(0), i64p(0), 0.0, false),
			Entry("hidden: unknown, not zero", nil, nil, 0.0, false),
			Entry("done without a total", i64p(5), nil, 0.0, false),
		)
	})

	Describe("TableMaintenance", func() {
		It("computes the dead ratio from all tuples, 0 for an empty table", func() {
			Expect(client.TableMaintenance{Live: 750, Dead: 250}.DeadRatio()).To(BeNumerically("~", 0.25, 1e-9))
			Expect(client.TableMaintenance{Live: 0, Dead: 10}.DeadRatio()).To(BeNumerically("~", 1.0, 1e-9))
			Expect(client.TableMaintenance{}.DeadRatio()).To(BeZero())
		})

		It("measures XID age against the table's freeze limit and the 2^31 wraparound limit", func() {
			t := client.TableMaintenance{XIDAge: 100_000_000, FreezeMaxAge: 200_000_000}
			Expect(t.FreezePercent()).To(BeNumerically("~", 50.0, 1e-9))
			Expect(t.WraparoundPercent()).To(BeNumerically("~", 4.656612873, 1e-6))
			Expect(client.TableMaintenance{XIDAge: 1}.FreezePercent()).To(BeZero(), "no limit, no percentage")
			Expect(client.TableMaintenance{XIDAge: -5, FreezeMaxAge: 10}.FreezePercent()).To(BeZero())
		})

		It("reports the later of the manual and automatic times", func() {
			early, late := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
			Expect(client.TableMaintenance{}.LastVacuumed()).To(BeNil())
			Expect(*client.TableMaintenance{LastVacuum: &early}.LastVacuumed()).To(Equal(early))
			Expect(*client.TableMaintenance{LastAutovacuum: &late}.LastVacuumed()).To(Equal(late))
			Expect(*client.TableMaintenance{LastVacuum: &early, LastAutovacuum: &late}.LastVacuumed()).To(Equal(late))
			Expect(*client.TableMaintenance{LastVacuum: &late, LastAutovacuum: &early}.LastVacuumed()).To(Equal(late))
			Expect(*client.TableMaintenance{LastAnalyze: &early, LastAutoanalyze: &late}.LastAnalyzed()).To(Equal(late))
		})
	})

	It("measures a database's age against autovacuum_freeze_max_age and 2^31", func() {
		d := client.DatabaseAge{Name: "app", XIDAge: 1 << 30}
		Expect(d.WraparoundPercent()).To(BeNumerically("~", 50.0, 1e-9))
		Expect(d.FreezePercent(200_000_000)).To(BeNumerically("~", 536.870912, 1e-6))
		Expect(d.FreezePercent(0)).To(BeZero())
	})
})
