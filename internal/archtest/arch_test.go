package archtest

import (
	"bufio"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	moduleDefault = "git.packden.us/crueber/metis"
	wailsPrefix   = "github.com/wailsapp/wails/v3"
)

var domainPackages = map[string]bool{
	"internal/auth":     true,
	"internal/audit":    true,
	"internal/acl":      true,
	"internal/block":    true,
	"internal/page":     true,
	"internal/dbview":   true,
	"internal/comment":  true,
	"internal/notify":   true,
	"internal/search":   true,
	"internal/realtime": true,
	"internal/jobs":     true,
	"internal/mailer":   true,
	"internal/blob":     true,
}

func findModuleRoot(t *testing.T) (string, string) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		goModPath := filepath.Join(dir, "go.mod")
		if f, err := os.Open(goModPath); err == nil {
			defer f.Close()
			scanner := bufio.NewScanner(f)
			modName := moduleDefault
			for scanner.Scan() {
				line := strings.TrimSpace(scanner.Text())
				if strings.HasPrefix(line, "module ") {
					modName = strings.TrimSpace(strings.TrimPrefix(line, "module "))
					break
				}
			}
			return dir, modName
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod from working directory")
		}
		dir = parent
	}
}

func pkgImportIs(imp, target string) bool {
	return imp == target || strings.HasPrefix(imp, target+"/")
}

func checkModuleBoundaries(root, modName string) (int, []string, error) {
	serverPkg := modName + "/internal/server"
	viewPkg := modName + "/internal/view"

	fset := token.NewFileSet()
	var checkedFiles int
	var violations []string

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "testdata" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}

		relFile, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relPkg := filepath.ToSlash(filepath.Dir(relFile))
		checkedFiles++

		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			violations = append(violations, relFile+": parse error: "+err.Error())
			return nil
		}

		for _, spec := range f.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				violations = append(violations, relFile+": invalid import literal: "+err.Error())
				continue
			}

			// (a) internal/store NEVER imports internal/server or internal/view
			if relPkg == "internal/store" || strings.HasPrefix(relPkg, "internal/store/") {
				if pkgImportIs(imp, serverPkg) || pkgImportIs(imp, viewPkg) {
					violations = append(violations, "store boundary violation: "+relFile+" imports "+imp)
				}
			}

			// (b) domain packages NEVER import internal/server or internal/view
			for dom := range domainPackages {
				if relPkg == dom || strings.HasPrefix(relPkg, dom+"/") {
					if pkgImportIs(imp, serverPkg) || pkgImportIs(imp, viewPkg) {
						violations = append(violations, "domain boundary violation: "+relFile+" imports "+imp)
					}
				}
			}

			// (c) ONLY cmd/metis-desktop may import github.com/wailsapp/wails/v3
			if pkgImportIs(imp, wailsPrefix) {
				if relPkg != "cmd/metis-desktop" && !strings.HasPrefix(relPkg, "cmd/metis-desktop/") {
					violations = append(violations, "wails isolation violation: "+relFile+" imports "+imp)
				}
			}
		}
		return nil
	})
	return checkedFiles, violations, err
}

func TestArchitecturalBoundaries(t *testing.T) {
	root, modName := findModuleRoot(t)
	checkedFiles, violations, err := checkModuleBoundaries(root, modName)
	if err != nil {
		t.Fatalf("walk module root: %v", err)
	}
	if checkedFiles == 0 {
		t.Fatalf("expected to inspect at least one Go file under %s", root)
	}
	for _, v := range violations {
		t.Error(v)
	}
}

func TestBoundaryEnforcementDetectsViolations(t *testing.T) {
	tmp := t.TempDir()
	mod := "git.packden.us/crueber/metis"

	writeGo := func(rel, src string) {
		t.Helper()
		full := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeGo("internal/store/bad.go", "package store\nimport _ \"git.packden.us/crueber/metis/internal/server\"\n")
	writeGo("internal/auth/bad.go", "package auth\nimport _ \"git.packden.us/crueber/metis/internal/view\"\n")
	writeGo("cmd/metis/bad.go", "package main\nimport _ \"github.com/wailsapp/wails/v3/pkg/application\"\n")
	writeGo("cmd/metis-desktop/good.go", "package main\nimport _ \"github.com/wailsapp/wails/v3/pkg/application\"\n")

	checked, violations, err := checkModuleBoundaries(tmp, mod)
	if err != nil {
		t.Fatalf("checkModuleBoundaries: %v", err)
	}
	if checked != 4 {
		t.Fatalf("expected 4 checked files, got %d", checked)
	}
	if len(violations) != 3 {
		t.Fatalf("expected 3 violations (store, domain, wails), got %d: %v", len(violations), violations)
	}
}

func TestNoRawSQLOutsideStore(t *testing.T) {
	root, _ := findModuleRoot(t)
	forbidden := []string{"QueryContext(", "QueryRowContext(", "ExecContext("}
	var violations []string
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		relSlash := filepath.ToSlash(rel)
		if strings.HasPrefix(relSlash, "internal/store/") {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		text := string(raw)
		for _, tok := range forbidden {
			if strings.Contains(text, tok) {
				violations = append(violations, relSlash+": executes raw SQL via "+tok)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
	for _, v := range violations {
		t.Error(v)
	}
}
