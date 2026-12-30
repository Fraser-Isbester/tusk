package view

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// layers are the packages the TUI is built from, top to bottom. A layer may
// import the ones below it and never one above. Packages that are not in the
// list (theme, health, rules, ...) are not layers and anyone may use them.
var layers = []string{"view", "ui", "model", "render", "dao", "model1", "watch", "client"}

var _ = Describe("the layers", func() {
	const internal = "github.com/fraser-isbester/tusk/internal/"

	// layerOf returns the position of the layer an internal package path
	// (relative to internal/) belongs to. A subpackage belongs to its parent.
	layerOf := func(pkg string) (int, bool) {
		for i, l := range layers {
			if pkg == l || strings.HasPrefix(pkg, l+"/") {
				return i, true
			}
		}
		return 0, false
	}

	It("depend downward only", func() {
		var upward []string
		for at, layer := range layers {
			root := filepath.Join("..", layer)
			err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				// Specs are not part of the layering: a spec may build
				// whatever it needs around the code it drives.
				if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
					return nil
				}
				file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
				if err != nil {
					return err
				}
				for _, imp := range file.Imports {
					target, err := strconv.Unquote(imp.Path.Value)
					if err != nil {
						return err
					}
					if !strings.HasPrefix(target, internal) {
						continue
					}
					if to, ok := layerOf(strings.TrimPrefix(target, internal)); ok && to < at {
						upward = append(upward, filepath.ToSlash(path)+" imports "+target)
					}
				}
				return nil
			})
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(upward).To(BeEmpty(), "a lower layer must not import a higher one")
	})

	It("are all there, so that the check above is not checking nothing", func() {
		for _, layer := range layers {
			matches, err := filepath.Glob(filepath.Join("..", layer, "*.go"))
			Expect(err).NotTo(HaveOccurred())
			Expect(matches).NotTo(BeEmpty(), layer)
		}
	})
})
