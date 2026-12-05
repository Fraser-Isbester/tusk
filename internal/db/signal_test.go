package db_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/db"
)

var signalFuncs = []string{"pg_cancel_backend", "pg_terminate_backend"}

func mentionsSignal(s string) bool {
	for _, f := range signalFuncs {
		if strings.Contains(s, f) {
			return true
		}
	}
	return false
}

var _ = Describe("read-only DB", func() {
	// The pool connects lazily, so these specs need no server: a refused call
	// that tried to reach one would fail with a connection error instead.
	It("refuses every signaling method with ErrReadOnly before touching the server", func() {
		d, err := db.New("postgres://nobody@127.0.0.1:1/none?connect_timeout=1", db.WithReadOnly())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(d.Close)
		Expect(d.ReadOnly()).To(BeTrue())

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		target := db.BackendTarget(db.BackendID{PID: 1, BackendStart: time.Now()})
		for name, err := range map[string]error{
			"CancelQuery":          d.CancelQuery(ctx, 1),
			"TerminateBackend":     d.TerminateBackend(ctx, 1),
			"CancelQueryByID":      d.CancelQueryByID(ctx, target),
			"TerminateBackendByID": d.TerminateBackendByID(ctx, target),
			"zero target":          d.CancelQueryByID(ctx, db.Target{}),
		} {
			Expect(errors.Is(err, db.ErrReadOnly)).To(BeTrue(), name)
		}
	})

	It("is not read-only by default", func() {
		d, err := db.New("postgres://nobody@127.0.0.1:1/none")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(d.Close)
		Expect(d.ReadOnly()).To(BeFalse())
	})
})

// These specs are the tripwire for the read-only guarantee: a new SQL string
// that signals a backend, or a signaling method that skips allowSignal, fails
// here instead of silently bypassing readonly profiles.
var _ = Describe("signal call sites", func() {
	const home = "internal/db/signal.go"

	parse := func() map[string]*ast.File {
		root := filepath.Join("..", "..")
		files := map[string]*ast.File{}
		fset := token.NewFileSet()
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
		Expect(files).NotTo(BeEmpty())
		return files
	}

	It("keeps signal SQL out of every file but db/signal.go", func() {
		var offenders []string
		for path, f := range parse() {
			if strings.HasSuffix(path, home) {
				continue
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && mentionsSignal(lit.Value) {
					offenders = append(offenders, path)
				}
				return true
			})
		}
		Expect(offenders).To(BeEmpty(), "move signal SQL into internal/db/signal.go behind allowSignal")
	})

	It("checks allowSignal in every function of signal.go that uses the pool", func() {
		var f *ast.File
		for path, file := range parse() {
			if strings.HasSuffix(path, home) {
				f = file
			}
		}
		Expect(f).NotTo(BeNil())
		checked := 0
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == "allowSignal" {
				continue
			}
			usesPool, checks := false, false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "pool", "Pool":
					usesPool = true
				case "allowSignal":
					checks = true
				}
				return true
			})
			if usesPool {
				checked++
				Expect(checks).To(BeTrue(), "%s reaches the pool without calling allowSignal", fn.Name.Name)
			}
		}
		Expect(checked).To(BeNumerically(">=", 3))
	})
})
