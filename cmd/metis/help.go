package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"git.packden.us/crueber/metis/internal/config"
)

// isHelpArg reports whether arg is an explicit help flag.
func isHelpArg(arg string) bool {
	switch arg {
	case "-h", "--help", "-help":
		return true
	default:
		return false
	}
}

// wantsHelp reports whether args contain an explicit help flag before a "--"
// terminator.
func wantsHelp(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if isHelpArg(arg) {
			return true
		}
	}
	return false
}

// printFlagUsage renders fs usage to w without changing fs's configured output.
func printFlagUsage(w io.Writer, fs *flag.FlagSet) {
	dest := fs.Output()
	fs.SetOutput(w)
	fs.Usage()
	fs.SetOutput(dest)
}

// helpRequested prints usage to stdout and reports true when args ask for help.
// Callers must invoke it before parsing flags or touching any data.
func helpRequested(args []string, fs *flag.FlagSet, stdout io.Writer) bool {
	if !wantsHelp(args) {
		return false
	}
	printFlagUsage(stdout, fs)
	return true
}

// helpWordRequested treats a lone "help" argument as a help request. It is only
// used by commands that take no positional arguments, so "help" is unambiguous.
func helpWordRequested(args []string, fs *flag.FlagSet, stdout io.Writer) bool {
	if len(args) != 1 || args[0] != "help" {
		return false
	}
	printFlagUsage(stdout, fs)
	return true
}

// parseExit maps a flag.Parse error to an exit code. flag already printed usage
// for an explicit -h/--help, so that path exits 0 without repeating it.
func parseExit(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

func printCommandUsage(w io.Writer, fs *flag.FlagSet, synopsis, description string) {
	fmt.Fprintf(w, "Usage: %s\n", synopsis)
	if description != "" {
		fmt.Fprintf(w, "\n%s\n", description)
	}
	fmt.Fprintln(w, "\nFlags:")
	fs.PrintDefaults()
}

// checkKnownFlags rejects dashed arguments that fs does not declare. It mirrors
// config.Load's token walk so a flag value is never mistaken for a flag name.
func checkKnownFlags(fs *flag.FlagSet, args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		name, hasValue := splitFlagToken(arg)
		if fs.Lookup(name) == nil {
			return fmt.Errorf("unknown flag %q", arg)
		}
		if !hasValue && takesValue(fs, name) && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
		}
	}
	return nil
}

func splitFlagToken(arg string) (name string, hasValue bool) {
	body := strings.TrimPrefix(arg, "-")
	body = strings.TrimPrefix(body, "-")
	if i := strings.IndexByte(body, '='); i >= 0 {
		return body[:i], true
	}
	return body, false
}

func takesValue(fs *flag.FlagSet, name string) bool {
	f := fs.Lookup(name)
	if f == nil {
		return false
	}
	bf, ok := f.Value.(interface{ IsBoolFlag() bool })
	return !ok || !bf.IsBoolFlag()
}

// configFlagSet describes every flag config.Load accepts. It is used only to
// render help and reject unknown flags before a database or data directory is
// touched; resolved values come from config.Load itself.
func configFlagSet(name string, out io.Writer, defaultMode config.Mode) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(out)
	defaults := config.DefaultConfig()
	fs.String("config", "", "path to a metis.env configuration file")
	fs.String("mode", string(defaultMode), "runtime mode: standalone or server")
	fs.String("base-url", "", "public base URL (required in server mode)")
	fs.String("data-dir", defaults.DataDir, "data directory")
	fs.String("db-url", defaults.DBURL, "database path or URL")
	fs.String("db-key", "", "database encryption key")
	fs.String("addr", defaults.Addr, "public listener address")
	fs.String("admin-addr", defaults.AdminAddr, "admin listener address")
	fs.Bool("trust-proxy", defaults.TrustProxy, "trust forwarded headers from trusted proxies")
	fs.String("trusted-proxy-cidrs", defaults.TrustedProxyCIDRs, "comma-separated trusted proxy CIDRs")
	fs.String("log-level", defaults.LogLevel, "log level: debug, info, warn, or error")
	fs.Int64("max-upload-bytes", defaults.MaxUploadBytes, "maximum upload size in bytes")
	fs.Int64("workspace-quota-bytes", defaults.WorkspaceQuotaBytes, "per-workspace storage quota in bytes")
	fs.Duration("session-idle", defaults.SessionIdle, "session idle timeout")
	fs.Duration("session-absolute", defaults.SessionAbsolute, "absolute session lifetime")
	fs.String("secret-key", "", "session and token signing secret (32+ bytes in server mode)")
	fs.String("smtp-addr", "", "SMTP relay address")
	fs.String("smtp-from", "", "SMTP sender address")
	fs.String("smtp-username", "", "SMTP username")
	fs.String("smtp-password", "", "SMTP password")
	fs.String("mailer", "", "mailer: smtp, console, or noop")
	fs.String("clamav-addr", "", "ClamAV daemon address")
	fs.String("backup-target", "", "off-host backup target")
	fs.String("backup-encryption-key", "", "backup encryption key")
	fs.String("backup-age-recipient", "", "age recipient for encrypted backups")
	fs.Bool("dev", defaults.Dev, "enable local development defaults")
	return fs
}

func newServeFlagSet(out io.Writer) *flag.FlagSet {
	fs := configFlagSet("serve", out, config.ModeServer)
	fs.Bool("no-migrate", false, "skip pending migrations at startup")
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis serve [--no-migrate] [flags]",
			"Start the sharing server (server mode) or a standalone instance.\nConfiguration flags may also be set with METIS_* environment variables or metis.env.")
	}
	return fs
}

func newMigrateFlagSet(out io.Writer) *flag.FlagSet {
	fs := configFlagSet("migrate", out, config.ModeStandalone)
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis migrate [flags]",
			"Apply pending database migrations and verify migration checksums and FTS5.")
	}
	return fs
}

func newBackupFlagSet(out io.Writer) *flag.FlagSet {
	fs := configFlagSet("backup", out, config.ModeStandalone)
	fs.String("dest", "", "destination directory (default <data-dir>/backups/<UTC timestamp>)")
	fs.Bool("encrypt", false, "encrypt the snapshot after writing it")
	fs.Bool("json", false, "output backup manifest as JSON")
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis backup [--dest <dir>] [--encrypt] [--json] [flags]",
			"Back up the database with VACUUM INTO and write a blob manifest.\nWithout --dest, the snapshot is written to <data-dir>/backups/<UTC timestamp>.")
	}
	return fs
}

func newDoctorFlagSet(out io.Writer) *flag.FlagSet {
	fs := configFlagSet("doctor", out, config.ModeStandalone)
	fs.Bool("verify", false, "verify database integrity, checksums, FTS5, and the audit chain")
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis doctor [--verify] [flags]",
			"Print the redacted effective configuration and optionally verify database health.")
	}
	return fs
}

func printAuthUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: metis auth <login|status|logout> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Manage the remote web server CLI session.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  login    Sign in to a remote Metis server and save the session profile")
	fmt.Fprintln(w, "  status   Show the active mode, target, actor, and workspaces")
	fmt.Fprintln(w, "  logout   Revoke the saved remote session and remove the profile")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Run 'metis auth <command> --help' for command flags.")
}

func printPagesUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: metis pages <ls|get|create|append|update|delete> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Read and write pages in local SQLite or on a remote server.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  ls       List pages")
	fmt.Fprintln(w, "  get      Print a page as Markdown or JSON")
	fmt.Fprintln(w, "  create   Create a page, optionally from a template or with a body")
	fmt.Fprintln(w, "  append   Append Markdown blocks to a page")
	fmt.Fprintln(w, "  update   Update a page title, icon, or parent")
	fmt.Fprintln(w, "  delete   Move a page to the trash")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Run 'metis pages <command> --help' for command flags.")
}

func printDBUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: metis db <ls|rows|add-row|update-row|export-csv|import-csv> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "List databases, query or update rows, and export or import CSV.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  ls          List databases")
	fmt.Fprintln(w, "  rows        List rows in a database collection")
	fmt.Fprintln(w, "  add-row     Add a row to a database collection")
	fmt.Fprintln(w, "  update-row  Update a row title or property values")
	fmt.Fprintln(w, "  export-csv  Export a database collection view as CSV")
	fmt.Fprintln(w, "  import-csv  Import CSV from a file or stdin into a collection")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Run 'metis db <command> --help' for command flags.")
}

func printCommentUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: metis comment <ls|add> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "List or add comments on a page.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  ls   List comment threads on a page")
	fmt.Fprintln(w, "  add  Add a comment thread, optionally anchored to a block")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Run 'metis comment <command> --help' for command flags.")
}

func printUserUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: metis user <create> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Manage local users.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  create   Create a verified local user, optionally with a workspace")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Run 'metis user create --help' for command flags.")
}
