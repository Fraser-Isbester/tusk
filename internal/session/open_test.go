package session_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gleak"

	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/health"
	"github.com/fraser-isbester/tusk/internal/rules"
	"github.com/fraser-isbester/tusk/internal/session"
)

// refusedDSN points at a port nothing listens on.
func refusedDSN() string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	port := l.Addr().(*net.TCPAddr).Port
	Expect(l.Close()).To(Succeed())
	return fmt.Sprintf("postgres://u:pw@127.0.0.1:%d/d?sslmode=disable", port)
}

// blackholeDSN points at a listener that accepts and never answers, so a
// connection attempt hangs until its context ends.
func blackholeDSN() string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	done := make(chan struct{})
	// Both goroutines are started before this returns, so a caller that
	// snapshots goroutines afterwards sees them as the fixture's.
	go func() { <-done; _ = l.Close() }()
	go func() {
		defer GinkgoRecover()
		var held []net.Conn
		defer func() {
			for _, c := range held {
				_ = c.Close()
			}
		}()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
		}
	}()
	DeferCleanup(func() { close(done) })
	return fmt.Sprintf("postgres://u:pw@%s/d?sslmode=disable", l.Addr())
}

var _ = Describe("Opener.Open", func() {
	var (
		dials   atomic.Int32
		tunnels atomic.Int32 // closers called
	)

	dialer := func(dsn string) func(context.Context, config.Profile) (string, func() error, error) {
		return func(context.Context, config.Profile) (string, func() error, error) {
			dials.Add(1)
			return dsn, func() error { tunnels.Add(1); return nil }, nil
		}
	}

	BeforeEach(func() {
		dials.Store(0)
		tunnels.Store(0)
	})

	It("rejects what it can before touching the network", func() {
		o := session.Opener{Dial: dialer(refusedDSN())}

		_, err := o.Open(context.Background(), session.Spec{Name: "p", Profile: config.Profile{RefreshInterval: time.Millisecond}})
		Expect(err).To(MatchError(ContainSubstring("below the")))

		_, err = o.Open(context.Background(), session.Spec{Name: "p", Profile: config.Profile{Clipboard: "wat"}})
		Expect(err).To(HaveOccurred())

		_, err = o.Open(context.Background(), session.Spec{Name: "p", Profile: config.Profile{Explain: "maybe"}})
		Expect(err).To(HaveOccurred())

		_, err = o.Open(context.Background(), session.Spec{Name: "p", Profile: config.Profile{
			Rules: []rules.RuleConfig{{Name: "bad", Resource: "query", When: "nope(", Action: "log"}},
		}})
		Expect(err).To(MatchError(ContainSubstring(`rule "bad"`)))

		Expect(dials.Load()).To(BeZero())
	})

	It("returns a dial error as is and has nothing to close", func() {
		boom := errors.New("kubectl: no such context")
		o := session.Opener{Dial: func(context.Context, config.Profile) (string, func() error, error) {
			return "", nil, boom
		}}
		_, err := o.Open(context.Background(), session.Spec{Name: "p"})
		Expect(err).To(MatchError(boom))
	})

	It("closes the tunnel when the connection string is unusable", func() {
		o := session.Opener{Dial: dialer("postgres://%zz")}
		_, err := o.Open(context.Background(), session.Spec{Name: "p"})
		Expect(err).To(HaveOccurred())
		Expect(tunnels.Load()).To(Equal(int32(1)))
	})

	It("closes pool and tunnel when the server refuses, and classifies it as a connection problem", func() {
		ids := gleak.Goroutines()
		o := session.Opener{Dial: dialer(refusedDSN())}
		s, err := o.Open(context.Background(), session.Spec{Name: "p"})
		Expect(s).To(BeNil())
		Expect(err).To(HaveOccurred())
		Expect(health.Classify(err).Kind).To(Equal(health.KindConnection))
		Expect(tunnels.Load()).To(Equal(int32(1)))
		Eventually(gleak.Goroutines).ShouldNot(gleak.HaveLeaked(ids))
	})

	It("never puts the password in the error", func() {
		o := session.Opener{Dial: dialer(refusedDSN())}
		_, err := o.Open(context.Background(), session.Spec{Name: "p"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("pw"))
	})

	Describe("cancellation", func() {
		It("abandons a tunnel that is still coming up", func() {
			started := make(chan struct{})
			o := session.Opener{Dial: func(ctx context.Context, _ config.Profile) (string, func() error, error) {
				close(started)
				<-ctx.Done()
				return "", nil, ctx.Err()
			}}
			ctx, cancel := context.WithCancel(context.Background())
			errc := make(chan error, 1)
			go func() {
				defer GinkgoRecover()
				_, err := o.Open(ctx, session.Spec{Name: "p"})
				errc <- err
			}()
			Eventually(started).Should(BeClosed())
			cancel()
			Eventually(errc).Should(Receive(MatchError(context.Canceled)))
		})

		It("abandons a connection attempt that hangs, and closes pool and tunnel", func() {
			dsn := blackholeDSN() // its listener goroutines are the fixture's, not Open's
			ids := gleak.Goroutines()
			o := session.Opener{Dial: dialer(dsn)}
			ctx, cancel := context.WithCancel(context.Background())
			errc := make(chan error, 1)
			go func() {
				defer GinkgoRecover()
				_, err := o.Open(ctx, session.Spec{Name: "p"})
				errc <- err
			}()
			Eventually(dials.Load).Should(Equal(int32(1)))
			time.Sleep(100 * time.Millisecond) // let it reach the ping
			cancel()
			Eventually(errc, 3*time.Second).Should(Receive(MatchError(context.Canceled)))
			Expect(tunnels.Load()).To(Equal(int32(1)))
			Eventually(gleak.Goroutines).ShouldNot(gleak.HaveLeaked(ids))
		})

		It("stops a real tunnel command that never opens its port", func() {
			o := session.Opener{}
			profile := config.Profile{Connect: &config.ConnectConfig{Via: "exec", Command: []string{"sleep", "30"}}}
			ctx, cancel := context.WithCancel(context.Background())
			errc := make(chan error, 1)
			go func() {
				defer GinkgoRecover()
				_, err := o.Open(ctx, session.Spec{Name: "p", Profile: profile})
				errc <- err
			}()
			time.Sleep(300 * time.Millisecond)
			cancel()
			Eventually(errc, 5*time.Second).Should(Receive(MatchError(context.Canceled)))
		})
	})

	It("gives up after the connect timeout and classifies it as a timeout", func() {
		o := session.Opener{Dial: dialer(blackholeDSN()), ConnectTimeout: 300 * time.Millisecond}
		start := time.Now()
		_, err := o.Open(context.Background(), session.Spec{Name: "p"})
		Expect(err).To(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second))
		Expect(health.Classify(err).Kind).To(Equal(health.KindTimeout))
		Expect(tunnels.Load()).To(Equal(int32(1)))
	})
})
