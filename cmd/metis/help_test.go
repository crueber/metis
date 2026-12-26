package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func emptyEnv(string) string { return "" }

func assertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("help must not create files under %s, found %v", dir, names)
	}
}

func TestCLITopLevelHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"-h"}, {"--help"}, {"help"}} {
		var out, errBuf bytes.Buffer
		code := runWithIO(args, strings.NewReader(""), &out, &errBuf, emptyEnv)
		if code != 0 {
			t.Fatalf("metis %v exited %d: stderr=%q", args, code, errBuf.String())
		}
		if !strings.Contains(out.String(), "Usage: metis <command> [flags]") {
			t.Fatalf("metis %v missing top-level usage: stdout=%q", args, out.String())
		}
	}
}

func TestCLICommandHelpMatrix(t *testing.T) {
	stdin := strings.NewReader("")
	withStdin := func(fn func([]string, io.Reader, io.Writer, io.Writer, func(string) string) int) func([]string, io.Writer, io.Writer, func(string) string) int {
		return func(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
			return fn(args, stdin, stdout, stderr, getenv)
		}
	}

	type helpCase struct {
		name     string
		prefix   []string
		call     func([]string, io.Writer, io.Writer, func(string) string) int
		helpWord bool
	}
	cases := []helpCase{
		{name: "serve", call: runServe, helpWord: true},
		{name: "migrate", call: runMigrate, helpWord: true},
		{name: "backup", call: runBackup, helpWord: true},
		{name: "restore", call: runRestore, helpWord: true},
		{name: "user", call: withStdin(runUser), helpWord: true},
		{name: "user create", prefix: []string{"create"}, call: withStdin(runUser), helpWord: true},
		{name: "doctor", call: runDoctor, helpWord: true},
		{name: "update", call: runUpdate, helpWord: true},
		{name: "auth", call: withStdin(runAuth), helpWord: true},
		{name: "auth login", prefix: []string{"login"}, call: withStdin(runAuth), helpWord: true},
		{name: "auth status", prefix: []string{"status"}, call: withStdin(runAuth), helpWord: true},
		{name: "auth logout", prefix: []string{"logout"}, call: withStdin(runAuth), helpWord: true},
		{name: "workspaces", call: runWorkspaces, helpWord: true},
		{name: "pages", call: withStdin(runPages), helpWord: true},
		{name: "pages ls", prefix: []string{"ls"}, call: withStdin(runPages), helpWord: true},
		{name: "pages get", prefix: []string{"get"}, call: withStdin(runPages)},
		{name: "pages create", prefix: []string{"create"}, call: withStdin(runPages), helpWord: true},
		{name: "pages append", prefix: []string{"append"}, call: withStdin(runPages)},
		{name: "pages update", prefix: []string{"update"}, call: withStdin(runPages)},
		{name: "pages delete", prefix: []string{"delete"}, call: withStdin(runPages)},
		{name: "search", call: runSearch},
		{name: "db", call: withStdin(runDB), helpWord: true},
		{name: "db ls", prefix: []string{"ls"}, call: withStdin(runDB), helpWord: true},
		{name: "db rows", prefix: []string{"rows"}, call: withStdin(runDB)},
		{name: "db add-row", prefix: []string{"add-row"}, call: withStdin(runDB)},
		{name: "db update-row", prefix: []string{"update-row"}, call: withStdin(runDB)},
		{name: "db export-csv", prefix: []string{"export-csv"}, call: withStdin(runDB)},
		{name: "db import-csv", prefix: []string{"import-csv"}, call: withStdin(runDB), helpWord: true},
		{name: "comment", call: withStdin(runComment), helpWord: true},
		{name: "comment ls", prefix: []string{"ls"}, call: withStdin(runComment)},
		{name: "comment add", prefix: []string{"add"}, call: withStdin(runComment)},
		{name: "mcp", call: withStdin(runMCP), helpWord: true},
	}

	for _, tc := range cases {
		helpArgs := [][]string{{"-h"}, {"--help"}}
		if tc.helpWord {
			helpArgs = append(helpArgs, []string{"help"})
		}
		for _, helpArg := range helpArgs {
			home := t.TempDir()
			t.Setenv("HOME", home)
			dataDir := filepath.Join(t.TempDir(), "data")

			args := append([]string{}, tc.prefix...)
			args = append(args, helpArg...)
			if helpArg[0] != "help" {
				args = append(args, "--data-dir", dataDir)
			}

			var out, errBuf bytes.Buffer
			if code := tc.call(args, &out, &errBuf, emptyEnv); code != 0 {
				t.Fatalf("metis %s %v exited %d: stdout=%q stderr=%q", tc.name, helpArg, code, out.String(), errBuf.String())
			}
			combined := out.String() + errBuf.String()
			if want := "Usage: metis " + tc.name; !strings.Contains(combined, want) {
				t.Errorf("metis %s %v missing %q:\n%s", tc.name, helpArg, want, combined)
			}
			assertDirEmpty(t, home)
			if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
				t.Errorf("metis %s %v must not create data dir %s (err=%v)", tc.name, helpArg, dataDir, err)
			}
		}
	}
}

func TestCLIBackupHelpDoesNotCreateBackupDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	dest := filepath.Join(root, "backups", "run")
	dataDir := filepath.Join(root, "data")

	var out, errBuf bytes.Buffer
	code := runBackup([]string{"--dest", dest, "--data-dir", dataDir, "--help"}, &out, &errBuf, emptyEnv)
	if code != 0 {
		t.Fatalf("backup --help exited %d: stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Usage: metis backup") {
		t.Fatalf("backup --help missing usage: %q", out.String())
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("backup --help created destination %s (err=%v)", dest, err)
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Errorf("backup --help created data dir %s (err=%v)", dataDir, err)
	}
	assertDirEmpty(t, home)
}

func TestCLIHelpListsCommandFlags(t *testing.T) {
	cases := []struct {
		args []string
		want []string
	}{
		{args: []string{"serve", "--help"}, want: []string{"-no-migrate", "-data-dir", "-addr"}},
		{args: []string{"backup", "--help"}, want: []string{"-dest", "-encrypt", "-json", "-data-dir"}},
		{args: []string{"restore", "--help"}, want: []string{"-db", "-from-dir", "-target", "-age-identity"}},
		{args: []string{"user", "create", "--help"}, want: []string{"-email", "-admin", "-workspace", "-password"}},
		{args: []string{"pages", "create", "--help"}, want: []string{"-title", "-body-stdin", "-template"}},
		{args: []string{"db", "rows", "--help"}, want: []string{"-limit", "default 100", "-filter"}},
		{args: []string{"db", "update-row", "--help"}, want: []string{"-title", "-prop"}},
		{args: []string{"db", "export-csv", "--help"}, want: []string{"-view", "-out"}},
		{args: []string{"db", "import-csv", "--help"}, want: []string{"-collection", "-name", "-file"}},
		{args: []string{"comment", "add", "--help"}, want: []string{"-block-id", "-body-stdin"}},
		{args: []string{"workspaces", "--help"}, want: []string{"-json", "-workspace", "-data-dir"}},
		{args: []string{"version", "--help"}, want: []string{"Usage: metis version", "Print the build version"}},
	}
	for _, tc := range cases {
		var out, errBuf bytes.Buffer
		if code := runWithIO(tc.args, strings.NewReader(""), &out, &errBuf, emptyEnv); code != 0 {
			t.Fatalf("metis %v exited %d: stderr=%q", tc.args, code, errBuf.String())
		}
		combined := out.String() + errBuf.String()
		for _, want := range tc.want {
			if !strings.Contains(combined, want) {
				t.Errorf("metis %v help missing %q:\n%s", tc.args, want, combined)
			}
		}
	}
}

func TestCLIUnknownFlagsFail(t *testing.T) {
	cases := [][]string{
		{"serve", "--bogus"},
		{"migrate", "--bogus"},
		{"backup", "--bogus"},
		{"restore", "--bogus"},
		{"user", "create", "--bogus"},
		{"doctor", "--bogus"},
		{"auth", "login", "--bogus"},
		{"workspaces", "--bogus"},
		{"pages", "create", "--bogus"},
		{"search", "--bogus", "query"},
		{"db", "rows", "--bogus"},
		{"db", "update-row", "--bogus"},
		{"db", "export-csv", "--bogus"},
		{"db", "import-csv", "--bogus"},
		{"comment", "add", "--bogus"},
	}
	for _, args := range cases {
		home := t.TempDir()
		t.Setenv("HOME", home)
		var out, errBuf bytes.Buffer
		if code := runWithIO(args, strings.NewReader(""), &out, &errBuf, emptyEnv); code == 0 {
			t.Fatalf("metis %v must fail on an unknown flag: stdout=%q", args, out.String())
		}
		combined := out.String() + errBuf.String()
		if !strings.Contains(combined, "Usage") {
			t.Errorf("metis %v unknown flag missing usage hint:\n%s", args, combined)
		}
		assertDirEmpty(t, home)
	}
}
