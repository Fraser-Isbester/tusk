package main

import (
	"bytes"
	"log/slog"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

type captureSink struct{ kinds []rules.EventKind }

func (c *captureSink) ViolationEvent(_ rules.Violation, e rules.ViolationEvent) {
	c.kinds = append(c.kinds, e.Kind)
}

var _ = Describe("logSink", func() {
	It("forwards every event and mirrors sent and error to the operational log", func() {
		var logs bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		DeferCleanup(func() { slog.SetDefault(old) })

		next := &captureSink{}
		l := logSink{next: next}
		v := rules.Violation{RuleName: "r", Target: client.BackendTarget(client.BackendID{PID: 4}), ActionName: "terminate"}
		for _, k := range []rules.EventKind{rules.EventDetected, rules.EventSent, rules.EventError} {
			l.ViolationEvent(v, rules.ViolationEvent{Kind: k, Message: "m"})
		}

		Expect(next.kinds).To(HaveLen(3))
		Expect(logs.String()).To(ContainSubstring("level=INFO msg=\"action executed\""))
		Expect(logs.String()).To(ContainSubstring("level=WARN msg=\"action failed\""))
		Expect(strings.Count(logs.String(), "\n")).To(Equal(2))
	})
})
