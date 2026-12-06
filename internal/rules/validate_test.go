package rules_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/rules"
)

var _ = Describe("Validate", func() {
	boolPtr := func(b bool) *bool { return &b }

	good := func() rules.RuleConfig {
		return rules.RuleConfig{
			Name: "ok", Resource: "query", When: "duration > duration('5s')",
			Action: "cancel", Cooldown: "30s", DryRun: true,
		}
	}

	It("returns no findings for a good rule", func() {
		Expect(rules.Validate([]rules.RuleConfig{good()})).To(BeEmpty())
	})

	It("returns no findings for an empty rule list", func() {
		Expect(rules.Validate(nil)).To(BeEmpty())
	})

	type tc struct {
		mutate   func(*rules.RuleConfig)
		severity rules.Severity
		field    string
		contains string
	}
	DescribeTable("single bad rule",
		func(c tc) {
			r := good()
			c.mutate(&r)
			fs := rules.Validate([]rules.RuleConfig{r})
			Expect(fs).To(HaveLen(1))
			Expect(fs[0].Severity).To(Equal(c.severity))
			Expect(fs[0].Field).To(Equal(c.field))
			Expect(fs[0].Message).To(ContainSubstring(c.contains))
		},
		Entry("unknown resource", tc{func(r *rules.RuleConfig) { r.Resource = "table" }, rules.SeverityError, "resource", `unknown resource "table"`}),
		Entry("missing resource", tc{func(r *rules.RuleConfig) { r.Resource = "" }, rules.SeverityError, "resource", "resource is required"}),
		Entry("CEL syntax error with position", tc{func(r *rules.RuleConfig) { r.When = "duration >" }, rules.SeverityError, "when", "<input>:1:"}),
		Entry("CEL unknown field", tc{func(r *rules.RuleConfig) { r.When = "xact_duration > duration('5s')" }, rules.SeverityError, "when", "undeclared reference to 'xact_duration'"}),
		Entry("CEL type error", tc{func(r *rules.RuleConfig) { r.When = "duration > 5" }, rules.SeverityError, "when", "no matching overload"}),
		Entry("non-bool result", tc{func(r *rules.RuleConfig) { r.When = "pid + 1" }, rules.SeverityError, "when", "must return bool, got int"}),
		Entry("empty expression", tc{func(r *rules.RuleConfig) { r.When = "  " }, rules.SeverityError, "when", "empty"}),
		Entry("unknown action", tc{func(r *rules.RuleConfig) { r.Action = "kill" }, rules.SeverityError, "action", `unknown action "kill"`}),
		Entry("missing action", tc{func(r *rules.RuleConfig) { r.Action = "" }, rules.SeverityError, "action", "action is required"}),
		Entry("unparseable cooldown", tc{func(r *rules.RuleConfig) { r.Cooldown = "soon" }, rules.SeverityError, "cooldown", `invalid cooldown "soon"`}),
		Entry("negative cooldown", tc{func(r *rules.RuleConfig) { r.Cooldown = "-5s" }, rules.SeverityError, "cooldown", "must not be negative"}),
		Entry("missing name", tc{func(r *rules.RuleConfig) { r.Name = "" }, rules.SeverityError, "name", "no name"}),
		Entry("disabled", tc{func(r *rules.RuleConfig) { r.Enabled = boolPtr(false) }, rules.SeverityInfo, "enabled", "disabled"}),
		Entry("constant true", tc{func(r *rules.RuleConfig) { r.When = "true" }, rules.SeverityWarning, "when", "constant true"}),
		Entry("constant false", tc{func(r *rules.RuleConfig) { r.When = "false" }, rules.SeverityWarning, "when", "constant false"}),
		Entry("live terminate without cooldown", tc{func(r *rules.RuleConfig) {
			r.Action, r.DryRun, r.Cooldown = "terminate", false, ""
		}, rules.SeverityWarning, "cooldown", "no cooldown"}),
	)

	It("does not warn about terminate without cooldown under dry_run or with a cooldown", func() {
		a := good()
		a.Action, a.Cooldown, a.DryRun = "terminate", "", true
		b := good()
		b.Name, b.Action, b.Cooldown, b.DryRun = "b", "terminate", "1m", false
		Expect(rules.Validate([]rules.RuleConfig{a, b})).To(BeEmpty())
	})

	It("flags duplicate names within the list, naming the later rule", func() {
		a, b := good(), good()
		fs := rules.Validate([]rules.RuleConfig{a, b})
		Expect(fs).To(HaveLen(1))
		Expect(fs[0]).To(Equal(rules.Finding{
			Rule: "ok", Severity: rules.SeverityError, Field: "name", Message: `duplicate rule name "ok"`,
		}))
	})

	It("labels unnamed rules by position and does not treat them as duplicates", func() {
		a, b := good(), good()
		a.Name, b.Name = "", ""
		fs := rules.Validate([]rules.RuleConfig{a, b})
		Expect(fs).To(HaveLen(2))
		Expect(fs[0].Rule).To(Equal("#1"))
		Expect(fs[1].Rule).To(Equal("#2"))
	})

	It("reports every problem in a rule, not just the first", func() {
		fs := rules.Validate([]rules.RuleConfig{{
			Name: "bad", Resource: "query", When: "nope > 1", Action: "kill", Cooldown: "-1m",
		}})
		fields := make([]string, 0, len(fs))
		for _, f := range fs {
			fields = append(fields, f.Field)
		}
		Expect(fields).To(ConsistOf("when", "action", "cooldown"))
	})

	It("does not type-check the expression when the resource is unknown", func() {
		r := good()
		r.Resource = "bogus"
		Expect(rules.Validate([]rules.RuleConfig{r})).To(HaveLen(1))
	})

	It("agrees with BuildRules on what compiles", func() {
		for _, r := range []rules.RuleConfig{
			good(),
			{Name: "a", Resource: "query", When: "pid + 1", Action: "log"},
			{Name: "b", Resource: "lock", When: "wait_duration > duration('1s')", Action: "kill"},
			{Name: "c", Resource: "transaction", When: "lock_count > 0", Action: "log", Cooldown: "x"},
		} {
			_, buildErr := rules.BuildRules([]rules.RuleConfig{r}, false)
			Expect(rules.HasErrors(rules.Validate([]rules.RuleConfig{r}))).To(Equal(buildErr != nil), r.Name)
		}
	})

	It("lists only actions that resolve", func() {
		for _, a := range rules.ActionNames {
			r := good()
			r.Action = a
			Expect(rules.Validate([]rules.RuleConfig{r})).To(BeEmpty(), a)
		}
	})
})

var _ = Describe("Starter pack", func() {
	It("decodes into rules", func() {
		rs, err := rules.StarterRules()
		Expect(err).NotTo(HaveOccurred())
		Expect(rs).NotTo(BeEmpty())
	})

	It("passes Validate with zero findings of any severity (clean under --strict)", func() {
		rs, err := rules.StarterRules()
		Expect(err).NotTo(HaveOccurred())
		Expect(rules.Validate(rs)).To(BeEmpty())
		_, err = rules.BuildRules(rs, false)
		Expect(err).NotTo(HaveOccurred())
	})

	It("ships every rule dry-run with a non-zero cooldown", func() {
		rs, err := rules.StarterRules()
		Expect(err).NotTo(HaveOccurred())
		for _, r := range rs {
			Expect(r.DryRun).To(BeTrue(), r.Name)
			Expect(r.Cooldown).NotTo(BeEmpty(), r.Name)
			Expect(r.Cooldown).NotTo(Equal("0s"), r.Name)
		}
	})

	It("returns a defensive copy of the YAML", func() {
		a := rules.StarterYAML()
		a[0] = 'X'
		Expect(rules.StarterYAML()[0]).NotTo(Equal(byte('X')))
	})
})
