package txcheck

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/go/packages"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer, "txcases")
}

func TestProject(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var patterns []string
	seen := make(map[string]bool)
	// Discover source trees without walking web and record directory reads for Go's test cache.
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") ||
				strings.HasPrefix(name, "_") || path == filepath.Join(root, "web") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		pattern := "."
		if dir, _, found := strings.Cut(filepath.ToSlash(rel), "/"); found {
			pattern = "./" + dir + "/..."
		}
		if !seen[pattern] {
			seen[pattern] = true
			patterns = append(patterns, pattern)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(patterns) == 0 {
		t.Fatal("no packages to check")
	}

	pkgs, err := packages.Load(&packages.Config{
		Dir: root,
		Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps |
			packages.NeedCompiledGoFiles | packages.NeedExportFile | packages.NeedTypesSizes,
	}, patterns...)
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) == 0 {
		t.Fatal("no packages to check")
	}
	for _, pkg := range pkgs {
		for _, err := range pkg.Errors {
			t.Error(err)
		}
		if len(pkg.Errors) == 0 && (pkg.PkgPath == commonPath || pkg.Imports[commonPath] != nil) {
			checkPackage(t, pkg)
		}
	}
}

func checkPackage(t *testing.T, pkg *packages.Package) {
	t.Helper()
	fset := token.NewFileSet()
	var files []*ast.File
	for _, filename := range pkg.CompiledGoFiles {
		// Reading the sources in the test process records them as cache inputs.
		file, err := parser.ParseFile(fset, filename, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}

	// Use the running toolchain's importer to read dependency export data.
	config := types.Config{
		Sizes: pkg.TypesSizes,
		Importer: importer.ForCompiler(fset, runtime.Compiler, func(path string) (io.ReadCloser, error) {
			if dep := pkg.Imports[path]; dep != nil && dep.ExportFile != "" {
				return os.Open(dep.ExportFile)
			}
			return nil, fmt.Errorf("missing export data for %q", path)
		}),
	}
	info := &types.Info{
		Types:      make(map[ast.Expr]types.TypeAndValue),
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
		Scopes:     make(map[ast.Node]*types.Scope),
	}
	typed, err := config.Check(pkg.PkgPath, fset, files, info)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Analyzer.Run(&analysis.Pass{
		Analyzer:  Analyzer,
		Fset:      fset,
		Files:     files,
		Pkg:       typed,
		TypesInfo: info,
		Report: func(diagnostic analysis.Diagnostic) {
			t.Errorf("%s: %s", fset.Position(diagnostic.Pos), diagnostic.Message)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}
