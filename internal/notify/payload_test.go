package notify_test

import (
	"context"
	"encoding/json"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/audit"
	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/notify"
	"github.com/fraser-isbester/tusk/internal/rules"
)

func sendOne(typ string, v rules.Violation, e rules.ViolationEvent, ev string) request {
	GinkgoHelper()
	rcv := newReceiver(200)
	p := mustPlan(map[string]notify.Config{"n": {Type: typ, URL: rcv.URL + "/hook"}}, nil, env(nil))
	msg := notify.Message{Profile: "prod", Event: ev, Record: audit.NewRecord(v, e)}
	Expect(p.Specs[0].Notifier.Notify(context.Background(), msg)).To(Succeed())
	Expect(rcv.Requests()).To(HaveLen(1))
	return rcv.Requests()[0]
}

var _ = Describe("generic webhook payload", func() {
	It("is the audit record plus schema, profile and version", func() {
		req := sendOne("webhook", violation("kill-idle", 4242, false), event(rules.EventSent), "sent")

		Expect(req.Header.Get("Content-Type")).To(Equal("application/json"))
		// Golden: field names are those of the audit log, plus the three envelope fields.
		Expect(req.Body).To(MatchJSON(`{
			"schema": 1,
			"profile": "prod",
			"tuskd": "v9.9.9",
			"time": "2026-01-02T03:04:05.000000006Z",
			"seq": 3,
			"violation_id": 0,
			"kind": "sent",
			"message": "m",
			"rule": "kill-idle",
			"resource": "query",
			"pid": 4242,
			"action": "terminate",
			"dry_run": false,
			"user": "app",
			"app": "billing",
			"database": "prod",
			"state": "idle in transaction",
			"query": "SELECT 1"
		}`))
	})

	It("reports a dry run as the action event with dry_run true", func() {
		req := sendOne("webhook", violation("kill-idle", 7, true), event(rules.EventAction), "dry_run")
		var got map[string]any
		Expect(json.Unmarshal(req.Body, &got)).To(Succeed())
		Expect(got).To(HaveKeyWithValue("kind", "action"))
		Expect(got).To(HaveKeyWithValue("dry_run", true))
	})

	It("carries blocking_pid for lock violations", func() {
		v := rules.Violation{RuleName: "l", ResourceType: rules.ResourceLock, Target: client.BackendTarget(client.BackendID{PID: 7}), ActionName: "log",
			LockSnap: &client.Lock{BlockedPID: 7, BlockingPID: 9}}
		req := sendOne("webhook", v, event(rules.EventDetected), "detected")
		Expect(string(req.Body)).To(ContainSubstring(`"blocking_pid":9`))
	})
})

var _ = Describe("Slack payload", func() {
	slackText := func(req request) string {
		GinkgoHelper()
		var body map[string]any
		Expect(json.Unmarshal(req.Body, &body)).To(Succeed())
		Expect(body).To(HaveLen(1))
		return body["text"].(string)
	}

	It("is a one-line summary", func() {
		req := sendOne("slack", violation("kill-idle", 4242, false), event(rules.EventSent), "sent")
		Expect(slackText(req)).To(Equal("*tuskd* rule `kill-idle`: terminate executed [prod] (pid 4242, user app, app billing, db prod) `SELECT 1`"))
	})

	It("says what a dry run would have done, and includes the failure on error", func() {
		Expect(slackText(sendOne("slack", violation("r", 1, true), event(rules.EventAction), "dry_run"))).
			To(ContainSubstring("dry run, would terminate"))
		e := event(rules.EventError)
		e.Message = "permission denied\nfor pid"
		text := slackText(sendOne("slack", violation("r", 1, false), e, "error"))
		Expect(text).To(ContainSubstring("terminate FAILED"))
		Expect(text).To(ContainSubstring("permission denied for pid"))
		Expect(text).NotTo(ContainSubstring("\n"))
	})

	It("cannot be made to mention or link by a query or application name", func() {
		v := violation("r", 1, false)
		v.QuerySnap.QueryText = "SELECT '<!channel>', '<https://evil|click>', '<@U123>' -- & `code`\nline2"
		v.QuerySnap.App = "<!here>"
		text := slackText(sendOne("slack", v, event(rules.EventSent), "sent"))

		Expect(text).NotTo(ContainSubstring("<"))
		Expect(text).NotTo(ContainSubstring(">"))
		Expect(text).To(ContainSubstring("&lt;!channel&gt;"))
		Expect(text).To(ContainSubstring("&lt;https://evil|click&gt;"))
		Expect(text).To(ContainSubstring("&lt;!here&gt;"))
		Expect(text).To(ContainSubstring("-- &amp; 'code' line2"), "ampersand escaped, backticks neutralized, newlines folded")
		Expect(strings.Count(text, "`")).To(Equal(4), "only our own two code spans")
	})

	It("folds and neutralizes user, app, database and the error message like the query", func() {
		v := violation("r", 1, false)
		v.QuerySnap.User = "u`ser\nx"
		v.QuerySnap.App = "a`pp\n<@U1>"
		v.QuerySnap.Database = "d`b\ny"
		e := event(rules.EventError)
		e.Message = "bad `thing`\n<!here>"
		text := slackText(sendOne("slack", v, e, "error"))

		Expect(text).NotTo(ContainSubstring("\n"))
		Expect(text).NotTo(ContainSubstring("<"))
		Expect(text).To(ContainSubstring("user u'ser x"))
		Expect(text).To(ContainSubstring("app a'pp &lt;@U1&gt;"))
		Expect(text).To(ContainSubstring("db d'b y"))
		Expect(text).To(ContainSubstring("bad 'thing' &lt;!here&gt;"))
		Expect(strings.Count(text, "`")).To(Equal(4), "only our own two code spans")
	})

	It("truncates long queries on a rune boundary", func() {
		v := violation("r", 1, false)
		v.QuerySnap.QueryText = strings.Repeat("é", 500)
		text := slackText(sendOne("slack", v, event(rules.EventSent), "sent"))
		Expect(strings.Count(text, "é")).To(Equal(200))
		Expect(text).To(HaveSuffix("…`"))
	})
})
