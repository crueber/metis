package archtest

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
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

// rawSQLOutsideStoreAllowlist is intentionally restricted to the offline CLI data-migration
// tool (`metis migrate-data`), which introspects SQLite and PostgreSQL schemas dynamically to
// copy canonical tables and verify row-level SHA-256 parity. No other package outside
// internal/store may open database handles, execute raw SQL, or build SQL strings.
var rawSQLOutsideStoreAllowlist = map[string]bool{
	"cmd/metis/migrate_data.go": true,
}

var sqlConcatSnippetRe = regexp.MustCompile(`(?is)\b(?:select\s+.+\s+from|insert\s+into|update\s+[a-z0-9_]+\s+set|delete\s+from|create\s+table|drop\s+table|alter\s+table)\b`)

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

func checkNoRawSQLOutsideStore(root string) ([]string, error) {
	forbiddenTokens := []string{
		"QueryContext(",
		"QueryRowContext(",
		"ExecContext(",
		"sql.Open(",
		"sql.OpenDB(",
	}
	var violations []string
	fset := token.NewFileSet()

	for _, top := range []string{"internal", "cmd"} {
		dir := filepath.Join(root, top)
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			relSlash := filepath.ToSlash(rel)
			if strings.HasPrefix(relSlash, "internal/store/") || rawSQLOutsideStoreAllowlist[relSlash] {
				return nil
			}
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			text := string(raw)
			for _, tok := range forbiddenTokens {
				if strings.Contains(text, tok) {
					violations = append(violations, relSlash+": executes raw SQL or opens DB via "+tok)
				}
			}

			f, perr := parser.ParseFile(fset, path, raw, 0)
			if perr != nil {
				violations = append(violations, relSlash+": parse error: "+perr.Error())
				return nil
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.BinaryExpr:
					if node.Op == token.ADD && exprHasSQLStringLiteral(node) {
						pos := fset.Position(node.Pos())
						violations = append(violations, relSlash+":"+strconv.Itoa(pos.Line)+": builds string-concatenated SQL outside internal/store")
						return false
					}
				case *ast.CallExpr:
					if isFmtSprintfCall(node) && len(node.Args) > 0 && exprHasSQLStringLiteral(node.Args[0]) {
						pos := fset.Position(node.Pos())
						violations = append(violations, relSlash+":"+strconv.Itoa(pos.Line)+": formats SQL via fmt.Sprintf outside internal/store")
						return false
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return violations, nil
}

func exprHasSQLStringLiteral(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if sqlConcatSnippetRe.MatchString(val) {
			found = true
			return false
		}
		return true
	})
	return found
}

func isFmtSprintfCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "fmt" && sel.Sel.Name == "Sprintf"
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
	violations, err := checkNoRawSQLOutsideStore(root)
	if err != nil {
		t.Fatalf("checkNoRawSQLOutsideStore: %v", err)
	}
	for _, v := range violations {
		t.Error(v)
	}
}

func TestNoRawSQLOutsideStoreDetectsViolations(t *testing.T) {
	tmp := t.TempDir()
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

	// Allowed: internal/store and allowlisted cmd/metis/migrate_data.go
	writeGo("internal/store/ok.go", "package store\nimport \"database/sql\"\nfunc f() { _, _ = sql.Open(\"sqlite\", \":memory:\") }\n")
	writeGo("cmd/metis/migrate_data.go", "package main\nimport \"database/sql\"\nfunc m(db *sql.DB) { _ = \"SELECT id FROM page WHERE id = \" + \"1\" }\n")
	// Forbidden: cmd/ SQL open, cmd/ concatenated SQL, internal/ ExecContext + Sprintf SQL
	writeGo("cmd/metis/bad_open.go", "package main\nimport \"database/sql\"\nfunc f() { _, _ = sql.OpenDB(nil) }\n")
	writeGo("cmd/metis-desktop/bad_concat.go", "package main\nfunc q(tbl string) string { return \"SELECT id FROM \" + tbl }\n")
	writeGo("internal/server/bad_exec.go", "package server\nimport (\"context\"; \"database/sql\"; \"fmt\")\nfunc f(ctx context.Context, tx *sql.Tx) { _, _ = tx.ExecContext(ctx, fmt.Sprintf(\"DELETE FROM page WHERE id = '%s'\", \"x\")) }\n")

	violations, err := checkNoRawSQLOutsideStore(tmp)
	if err != nil {
		t.Fatalf("checkNoRawSQLOutsideStore: %v", err)
	}
	if len(violations) != 4 {
		t.Fatalf("expected 4 violations (sql.OpenDB, concat SQL, ExecContext, fmt.Sprintf SQL), got %d: %v", len(violations), violations)
	}
}
