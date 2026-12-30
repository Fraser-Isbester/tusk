package client_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The read-only guarantee rests on one structure: every pg_cancel_backend and
// pg_terminate_backend goes through (*DB).signalRow in internal/client/signal.go,
// which calls allowSignal before it touches the pool, and no other code can
// reach the signal SQL. These specs check that on the AST of every non-test Go
// file in the repository, so a new signal path fails the build of this package's
// tests instead of silently bypassing readonly profiles.
//
// What they find: a signal function name that a constant-string evaluation of
// any expression in the repository can produce, outside signalRow. That covers
// literals, concatenation ("pg_"+"terminate_backend"), named constants and
// variables (including ones defined in another file), and fmt.Sprintf with
// literal formats and arguments. They also fail on any use of signalRow outside
// signal.go, and if signalRow does not call allowSignal before its first use of
// the pool.
//
// What they cannot find, and nothing in this repository can: SQL assembled from
// runtime data (read from a file, the environment, or the database), and callers
// that use the exported (*DB).Pool() to run their own SQL. Those are outside any
// source check. The guarantee is therefore a client-side one for code in this
// repository; a role without pg_signal_backend is the server-side one.

const (
	signalHome   = "internal/client/signal.go"
	signalExec   = "signalRow"
	guardCheck   = "allowSignal"
	unknownPart  = "\x00"
	maxVariants  = 64
	maxEvalDepth = 12
)

var signalNames = []string{"pg_cancel_backend", "pg_terminate_backend"}

// evaluator computes the possible constant string values of expressions.
//
// Identifiers resolve first against the declaration being checked (so a local
// named fn in one function is not confused with another's), then against
// package-level constants and variables of any file.
type evaluator struct {
	pkg   map[string][]ast.Expr // package-level identifier -> its values
	local map[string][]ast.Expr // identifiers assigned inside the current declaration
}

// collect records every identifier definition under root.
func collect(root ast.Node, into map[string][]ast.Expr) {
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			if len(n.Names) == len(n.Values) {
				for i, id := range n.Names {
					into[id.Name] = append(into[id.Name], n.Values[i])
				}
			}
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i, l := range n.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						into[id.Name] = append(into[id.Name], n.Rhs[i])
					}
				}
			}
		}
		return true
	})
}

func newEvaluator(files map[string]*ast.File) *evaluator {
	ev := &evaluator{pkg: map[string][]ast.Expr{}}
	for _, f := range files {
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok {
				collect(gd, ev.pkg)
			}
		}
	}
	return ev
}

// enter makes the identifiers defined inside decl visible to eval.
func (ev *evaluator) enter(decl ast.Decl) {
	ev.local = map[string][]ast.Expr{}
	if fn, ok := decl.(*ast.FuncDecl); ok {
		collect(fn, ev.local)
	}
}

func capped(v []string) []string {
	if len(v) > maxVariants {
		return v[:maxVariants]
	}
	return v
}

// eval returns the values e can take; parts it cannot know are unknownPart, so
// the literal text around them is still checked.
func (ev *evaluator) eval(e ast.Expr, depth int) []string {
	if depth > maxEvalDepth {
		return []string{unknownPart}
	}
	switch e := e.(type) {
	case *ast.BasicLit:
		switch e.Kind {
		case token.STRING:
			if s, err := strconv.Unquote(e.Value); err == nil {
				return []string{s}
			}
		case token.INT, token.FLOAT, token.CHAR:
			return []string{e.Value}
		}
	case *ast.ParenExpr:
		return ev.eval(e.X, depth+1)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			var out []string
			for _, l := range ev.eval(e.X, depth+1) {
				for _, r := range ev.eval(e.Y, depth+1) {
					out = append(out, l+r)
				}
			}
			return capped(out)
		}
	case *ast.Ident:
		defs, ok := ev.local[e.Name]
		if !ok {
			defs, ok = ev.pkg[e.Name]
		}
		if ok {
			var out []string
			for _, d := range defs {
				out = append(out, ev.eval(d, depth+1)...)
			}
			return capped(out)
		}
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf" && len(e.Args) > 0 {
				return ev.sprintf(e, depth)
			}
		}
	}
	return []string{unknownPart}
}

// sprintf substitutes each verb in the format with the first evaluated value of
// the matching argument. Taking one value per argument keeps this cheap; a
// format with literal text around an unknown argument still shows that text.
func (ev *evaluator) sprintf(call *ast.CallExpr, depth int) []string {
	formats := ev.eval(call.Args[0], depth+1)
	out := make([]string, 0, len(formats))
	for _, format := range formats {
		var b strings.Builder
		arg := 1
		for i := 0; i < len(format); i++ {
			if format[i] != '%' || i+1 >= len(format) {
				b.WriteByte(format[i])
				continue
			}
			i++
			if format[i] == '%' {
				b.WriteByte('%')
				continue
			}
			for i < len(format) && strings.IndexByte("+-# 0123456789.", format[i]) >= 0 {
				i++
			}
			if arg < len(call.Args) {
				b.WriteString(ev.eval(call.Args[arg], depth+1)[0])
			} else {
				b.WriteString(unknownPart)
			}
			arg++
		}
		out = append(out, b.String())
	}
	return capped(out)
}

func mentionsSignal(vals []string) bool {
	for _, v := range vals {
		for _, n := range signalNames {
			if strings.Contains(v, n) {
				return true
			}
		}
	}
	return false
}

func parseSources(sources map[string]string) map[string]*ast.File {
	GinkgoHelper()
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for path, src := range sources {
		f, err := parser.ParseFile(fset, path, src, 0)
		Expect(err).NotTo(HaveOccurred(), path)
		files[path] = f
	}
	return files
}

func isExecutor(path string, d ast.Decl) bool {
	fn, ok := d.(*ast.FuncDecl)
	return ok && fn.Name.Name == signalExec && strings.HasSuffix(path, signalHome)
}

// signalViolations lists every place a signal function name can be produced, or
// the executor used, outside the executor itself.
func signalViolations(files map[string]*ast.File) []string {
	ev := newEvaluator(files)
	var out []string
	for path, f := range files {
		for _, decl := range f.Decls {
			if isExecutor(path, decl) {
				continue
			}
			ev.enter(decl)
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case ast.Expr:
					if mentionsSignal(ev.eval(n, 0)) {
						out = append(out, fmt.Sprintf("%s: expression can produce a signal function name", path))
						return false // the enclosing expression is reported once
					}
				}
				if id, ok := n.(*ast.Ident); ok && id.Name == signalExec && !strings.HasSuffix(path, signalHome) {
					out = append(out, fmt.Sprintf("%s: uses %s outside %s", path, signalExec, signalHome))
				}
				return true
			})
		}
	}
	sort.Strings(out)
	return out
}

// executorProblems checks that exactly one signalRow exists, in signal.go, and
// that it calls allowSignal before it first touches the pool.
func executorProblems(files map[string]*ast.File) []string {
	var found []*ast.FuncDecl
	for path, f := range files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == signalExec {
				if !isExecutor(path, d) {
					return []string{fmt.Sprintf("%s declares %s outside %s", path, signalExec, signalHome)}
				}
				found = append(found, fn)
			}
		}
	}
	if len(found) != 1 {
		return []string{fmt.Sprintf("want exactly one %s, found %d", signalExec, len(found))}
	}
	var check, pool token.Pos
	ast.Inspect(found[0].Body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			switch sel.Sel.Name {
			case guardCheck:
				if check == 0 || sel.Pos() < check {
					check = sel.Pos()
				}
			case "pool", "Pool":
				if pool == 0 || sel.Pos() < pool {
					pool = sel.Pos()
				}
			}
		}
		return true
	})
	switch {
	case pool == 0:
		return []string{signalExec + " never uses the pool"}
	case check == 0 || check > pool:
		return []string{signalExec + " uses the pool before calling " + guardCheck}
	}
	return nil
}

func repoSources() map[string]*ast.File {
	GinkgoHelper()
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() && (e.Name() == ".git" || e.Name() == ".claude") {
			return filepath.SkipDir
		}
		if e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(path)] = f
		return nil
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(files).To(HaveKey("../../" + signalHome))
	return files
}

// bareSignalers lists exported functions whose name sounds like signaling that
// take a parameter named pid, and methods of package client among them that do not
// take a Target. A bare PID names whatever backend holds it when the signal
// lands, so signaling goes through a verified Target or not at all.
func bareSignalers(files map[string]*ast.File) (offenders []string, signalers int) {
	sounds := func(name string) bool {
		l := strings.ToLower(name)
		return strings.Contains(l, "cancel") || strings.Contains(l, "terminate") ||
			strings.Contains(l, "signal") || strings.Contains(l, "kill")
	}
	for path, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() || !sounds(fn.Name.Name) {
				continue
			}
			takesTarget, takesPID := false, false
			for _, field := range fn.Type.Params.List {
				switch t := field.Type.(type) {
				case *ast.Ident:
					takesTarget = takesTarget || t.Name == "Target"
				case *ast.SelectorExpr:
					takesTarget = takesTarget || t.Sel.Name == "Target"
				}
				for _, n := range field.Names {
					if l := strings.ToLower(n.Name); l == "pid" || l == "pids" {
						takesPID = true
					}
				}
			}
			if strings.Contains(path, "internal/client/") && fn.Recv != nil {
				signalers++
				if !takesTarget {
					offenders = append(offenders, path+": "+fn.Name.Name+" does not take a client.Target")
				}
			}
			if takesPID {
				offenders = append(offenders, path+": "+fn.Name.Name+" takes a PID")
			}
		}
	}
	sort.Strings(offenders)
	return offenders, signalers
}

const cleanSignal = `package client

import "fmt"

func (d *DB) signalRow() {
	d.allowSignal()
	fn := "pg_cancel_backend"
	d.pool.QueryRow(nil, fmt.Sprintf("SELECT %s($1)", fn))
}
`

var _ = Describe("signal call sites", func() {
	It("reaches the signal SQL only inside signalRow", func() {
		Expect(signalViolations(repoSources())).To(BeEmpty())
	})

	It("has one signalRow that checks allowSignal before using the pool", func() {
		Expect(executorProblems(repoSources())).To(BeEmpty())
	})

	It("exports no signaling function that takes a bare PID or lacks a Target", func() {
		offenders, signalers := bareSignalers(repoSources())
		Expect(signalers).To(BeNumerically(">=", 2))
		Expect(offenders).To(BeEmpty())
	})

	Describe("the bare-PID checker", func() {
		It("flags a PID signaler and a db method without a Target", func() {
			offenders, _ := bareSignalers(parseSources(map[string]string{"internal/client/x.go": `package client

func (d *DB) CancelQuery(ctx int, pid int) error { return nil }
func (d *DB) TerminateAll(ctx int) error { return nil }
func (d *DB) TerminateBackendByID(ctx int, t Target) error { return nil }
`}))
			Expect(offenders).To(HaveLen(3)) // CancelQuery twice (no Target, takes PID), TerminateAll once
		})
	})

	Describe("the checker itself", func() {
		check := func(extra map[string]string) []string {
			GinkgoHelper()
			src := map[string]string{"internal/client/signal.go": cleanSignal}
			for k, v := range extra {
				src[k] = v
			}
			return signalViolations(parseSources(src))
		}

		It("accepts the clean executor", func() {
			Expect(check(nil)).To(BeEmpty())
			Expect(executorProblems(parseSources(map[string]string{"internal/client/signal.go": cleanSignal}))).To(BeEmpty())
		})

		It("catches a name split across a concatenation", func() {
			Expect(check(map[string]string{"internal/client/evil_a.go": `package client
func (d *DB) Vacuum(ctx, p int) { d.pool.Exec(ctx, "SELECT pg_"+"terminate_backend($1)", p) }`})).NotTo(BeEmpty())
		})

		It("catches a reused package-level query variable with no allowSignal", func() {
			Expect(check(map[string]string{"internal/client/evil_b.go": `package client
import "fmt"
var queryTerminateByTarget = fmt.Sprintf("SELECT %s(g.pid)", "pg_terminate_backend")
func (d *DB) Reap(ctx, p int) { d.pool.Exec(ctx, queryTerminateByTarget, p) }`})).NotTo(BeEmpty())
		})

		It("catches a name assembled from constants", func() {
			Expect(check(map[string]string{"internal/client/evil_c.go": `package client
const a = "pg_cancel"
const b = a + "_backend"
func (d *DB) Oops(ctx, p int) { d.pool.Exec(ctx, "SELECT "+b+"($1)", p) }`})).NotTo(BeEmpty())
		})

		It("catches use of the executor from another file", func() {
			Expect(check(map[string]string{"internal/client/evil_d.go": `package client
func (d *DB) Sneak(ctx, p int) { d.signalRow(ctx, 0, p, nil) }`})).NotTo(BeEmpty())
		})

		It("catches an executor that checks too late or not at all", func() {
			late := strings.Replace(cleanSignal, "d.allowSignal()\n", "", 1)
			Expect(executorProblems(parseSources(map[string]string{"internal/client/signal.go": late}))).NotTo(BeEmpty())
			after := strings.Replace(cleanSignal, "\td.allowSignal()\n", "", 1)
			after = strings.Replace(after, "\td.pool.", "\td.pool.", 1) + "func (d *DB) x() { d.allowSignal() }\n"
			Expect(executorProblems(parseSources(map[string]string{"internal/client/signal.go": after}))).NotTo(BeEmpty())
		})

		It("catches a second signalRow elsewhere", func() {
			Expect(executorProblems(parseSources(map[string]string{
				"internal/client/signal.go": cleanSignal,
				"internal/client/evil_e.go": "package client\nfunc (d *DB) signalRow() {}",
			}))).NotTo(BeEmpty())
		})
	})
})
