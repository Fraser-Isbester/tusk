package dao

import (
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/watch"
)

var _ Folder[client.Lock] = Locks{}

var _ = Describe("Locks", func() {
	pair := func(blocked, blocking int) client.Lock {
		return client.Lock{BlockedPID: blocked, BlockingPID: blocking, LockType: "relation", Mode: "ShareLock"}
	}

	It("takes the snapshot's lock pairs as its rows, in the snapshot's order", func() {
		snap := watch.Snapshot{At: time.Now(), Locks: []client.Lock{pair(4302, 4301), pair(4301, 4300)}}

		rows, _, err := Locks{}.Fold(snap)

		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]client.Lock{pair(4302, 4301), pair(4301, 4300)}))
	})

	It("keeps no history: a pair that is gone is gone", func() {
		d := Locks{}
		_, history, err := d.Fold(watch.Snapshot{Locks: []client.Lock{pair(4302, 4301), pair(4303, 4301)}})
		Expect(err).NotTo(HaveOccurred())
		Expect(history).To(BeEmpty())

		rows, history, err := d.Fold(watch.Snapshot{Locks: []client.Lock{pair(4303, 4301)}})

		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]client.Lock{pair(4303, 4301)}))
		Expect(history).To(BeEmpty())
	})

	It("answers a snapshot with no locks with no rows and no error", func() {
		rows, history, err := Locks{}.Fold(watch.Snapshot{At: time.Now()})

		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(BeEmpty())
		Expect(history).To(BeEmpty())
	})

	It("answers a snapshot whose lock fetch failed with that error and no rows", func() {
		denied := errors.New("permission denied")

		rows, history, err := Locks{}.Fold(watch.Snapshot{At: time.Now(), LocksErr: denied})

		Expect(err).To(BeIdenticalTo(denied))
		Expect(rows).To(BeEmpty())
		Expect(history).To(BeEmpty())
	})

	It("does not fail for the other resources' errors", func() {
		lost := errors.New("connection lost")
		snap := watch.Snapshot{
			QueriesErr:      lost,
			TransactionsErr: lost,
			Locks:           []client.Lock{pair(4302, 4301)},
		}

		rows, _, err := Locks{}.Fold(snap)

		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]client.Lock{pair(4302, 4301)}))
	})
})
