package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("audit output", func() {
	It("writes one JSON line per event to --audit-file and flushes on close", func() {
		path := filepath.Join(GinkgoT().TempDir(), "audit.jsonl")
		out, closeAudit, _, err := openAudit(path, io.Discard)
		Expect(err).NotTo(HaveOccurred())

		engine := rules.NewEngine(nil, nil, rules.WithRetention(5*time.Minute, 100), rules.WithDirectory(plainRoles{"app_user"}))
		engine.UpdateRules([]rules.Rule{mustRule("slow-query", "query", "true", "cancel")})
		engine.SetEventSink(audit.NewJSONSink(out))
		src := &fakeSource{queries: []client.Query{{ResourceBase: client.ResourceBase{PID: 5, State: "active", BackendType: "client backend", User: "app_user"}}}}
		evaluate(context.Background(), engine, fetch(src))
		Expect(closeAudit()).To(Succeed())

		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))

		data, err := os.ReadFile(path) //nolint:gosec // test-controlled path
		Expect(err).NotTo(HaveOccurred())
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		Expect(lines).To(HaveLen(2)) // detected, action (dry-run: no sent)
		var rec map[string]any
		Expect(json.Unmarshal([]byte(lines[1]), &rec)).To(Succeed())
		Expect(rec).To(HaveKeyWithValue("rule", "slow-query"))
		Expect(rec).To(HaveKeyWithValue("dry_run", true))
		Expect(rec).To(HaveKeyWithValue("pid", float64(5)))
	})

	It("uses stdout for '-' and never closes it", func() {
		var buf bytes.Buffer
		out, closeAudit, _, err := openAudit("-", &buf)
		Expect(err).NotTo(HaveOccurred())
		_, err = out.Write([]byte("x"))
		Expect(err).NotTo(HaveOccurred())
		Expect(buf.String()).To(Equal("x"))
		Expect(out).NotTo(BeAssignableToTypeOf(&os.File{})) // no Sync exposed
		_, hasSync := out.(interface{ Sync() error })
		Expect(hasSync).To(BeFalse())
		Expect(closeAudit()).To(Succeed())
	})

	It("fails when the audit file cannot be opened", func() {
		_, _, _, err := openAudit(filepath.Join(GinkgoT().TempDir(), "missing", "a.jsonl"), io.Discard)
		Expect(err).To(HaveOccurred())
	})

	It("validates --log-format", func() {
		DeferCleanup(func() { Expect(setupLogger(io.Discard, "text")).To(Succeed()) })
		Expect(setupLogger(io.Discard, "xml")).To(HaveOccurred())
		Expect(setupLogger(io.Discard, "json")).To(Succeed())
	})
})
