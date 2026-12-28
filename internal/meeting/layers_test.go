package meeting

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const modulePrefix = "github.com/luminyra/parley/"

// TestLayers enforces Parley's hexagonal dependency direction:
//   - internal/domain/* must not import application, adapter, port, pgx, net/http, or grpc.
//   - internal/application/* must not import adapter, port, pgx, net/http, or grpc.
//   - internal/port/* must not import adapter or pgx.
//   - internal/adapter/* must not import port.
func TestLayers(t *testing.T) {
	internalDeps, allDeps := parseImports(t, "../..")

	layerRules := []struct{ from, to string }{
		{"internal/domain/", "internal/application/"},
		{"internal/domain/", "internal/adapter/"},
		{"internal/domain/", "internal/port/"},
		{"internal/application/", "internal/adapter/"},
		{"internal/application/", "internal/port/"},
		{"internal/port/", "internal/adapter/"},
		{"internal/adapter/", "internal/port/"},
	}

	forbiddenExternal := []struct{ from, depPrefix string }{
		{"internal/domain/", "github.com/jackc/pgx"},
		{"internal/domain/", "net/http"},
		{"internal/domain/", "google.golang.org/grpc"},
		{"internal/application/", "github.com/jackc/pgx"},
		{"internal/application/", "net/http"},
		{"internal/application/", "google.golang.org/grpc"},
		{"internal/port/", "github.com/jackc/pgx"},
	}

	checked := 0
	for _, pkg := range slices.Sorted(func(yield func(string) bool) {
		for p := range internalDeps {
			if !yield(p) {
				return
			}
		}
	}) {
		for _, r := range layerRules {
			if !strings.HasPrefix(pkg+"/", r.from) {
				continue
			}
			checked++
			if path, ok := reaches(internalDeps, pkg, r.to); ok {
				t.Errorf("%s depends on %s: %s", pkg, r.to, strings.Join(path, " -> "))
			}
		}
		for _, r := range forbiddenExternal {
			if !strings.HasPrefix(pkg+"/", r.from) {
				continue
			}
			for _, dep := range allDeps[pkg] {
				if dep == r.depPrefix || strings.HasPrefix(dep, r.depPrefix+"/") {
					t.Errorf("%s must not import %s", pkg, dep)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no packages checked; module root not found")
	}
}

func parseImports(t *testing.T, root string) (internalDeps, allDeps map[string][]string) {
	t.Helper()
	internalDeps = map[string][]string{}
	allDeps = map[string][]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules" || name == "clients") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		if _, ok := internalDeps[pkg]; !ok {
			internalDeps[pkg] = nil
		}
		for _, spec := range f.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if !slices.Contains(allDeps[pkg], p) {
				allDeps[pkg] = append(allDeps[pkg], p)
			}
			if dep, ok := strings.CutPrefix(p, modulePrefix); ok && !slices.Contains(internalDeps[pkg], dep) {
				internalDeps[pkg] = append(internalDeps[pkg], dep)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return internalDeps, allDeps
}

func reaches(imports map[string][]string, pkg, prefix string) ([]string, bool) {
	seen := map[string]bool{pkg: true}
	var walk func(p string, path []string) ([]string, bool)
	walk = func(p string, path []string) ([]string, bool) {
		for _, dep := range imports[p] {
			next := append(slices.Clip(path), dep)
			if strings.HasPrefix(dep+"/", prefix) {
				return next, true
			}
			if seen[dep] {
				continue
			}
			seen[dep] = true
			if found, ok := walk(dep, next); ok {
				return found, true
			}
		}
		return nil, false
	}
	return walk(pkg, []string{pkg})
}
