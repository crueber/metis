package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/store"
)

var (
	version = "0.1.0-dev"
	commit  = "unknown"
)

func main() {
	os.Exit(runWithIO(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
}

func run(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return runWithIO(args, defaultStdin(), stdout, stderr, getenv)
}

func runWithIO(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "-h", "--help", "-help":
		printUsage(stdout)
		return 0
	case "help":
		if len(rest) > 0 && rest[0] != "help" && !isHelpArg(rest[0]) {
			return runWithIO(append(append([]string{}, rest...), "--help"), stdin, stdout, stderr, getenv)
		}
		printUsage(stdout)
		return 0
	case "--skill", "-skill", "skill":
		printSkill(stdout)
		printMigrateDataSkill(stdout)
		return 0
	case "version":
		if wantsHelp(rest) {
			fmt.Fprintln(stdout, "Usage: metis version")
			fmt.Fprintln(stdout, "")
			fmt.Fprintln(stdout, "Print the build version and commit.")
			return 0
		}
		fmt.Fprintf(stdout, "metis %s (%s)\n", version, commit)
		return 0
	case "auth":
		return runAuth(rest, stdin, stdout, stderr, getenv)
	case "workspaces", "ws":
		return runWorkspaces(rest, stdout, stderr, getenv)
	case "pages", "page":
		return runPages(rest, stdin, stdout, stderr, getenv)
	case "search":
		return runSearch(rest, stdout, stderr, getenv)
	case "db":
		return runDB(rest, stdout, stderr, getenv)
	case "comment", "comments":
		return runComment(rest, stdin, stdout, stderr, getenv)
	case "mcp":
		return runMCP(rest, stdin, stdout, stderr, getenv)
	case "serve":
		return runServe(rest, stdout, stderr, getenv)
	case "migrate":
		return runMigrate(rest, stdout, stderr, getenv)
	case "migrate-data":
		return runMigrateData(rest, stdout, stderr, getenv)
	case "backup":
		return runBackup(rest, stdout, stderr, getenv)
	case "restore":
		return runRestore(rest, stdout, stderr, getenv)
	case "user":
		return runUser(rest, stdout, stderr, getenv)
	case "doctor":
		return runDoctor(rest, stdout, stderr, getenv)
	default:
		fmt.Fprintf(stderr, "unknown subcommand %q\n\n", sub)
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: metis <command> [flags]")
	fmt.Fprintln(w, "       metis --skill")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Agent & Data Commands (local SQLite or remote --url web server):")
	fmt.Fprintln(w, "  --skill    Print the self-contained AI agent skill manual (Markdown)")
	fmt.Fprintln(w, "  auth       Manage remote web server login (login, status, logout)")
	fmt.Fprintln(w, "  workspaces List accessible workspaces")
	fmt.Fprintln(w, "  pages      Read, create, append, update, or delete pages")
	fmt.Fprintln(w, "  search     Full-text search across pages and blocks (FTS5)")
	fmt.Fprintln(w, "  db         List databases, query rows, and add rows")
	fmt.Fprintln(w, "  comment    List or add comments on a page")
	fmt.Fprintln(w, "  mcp        Run local stdio MCP server (local + connected remote workspaces)")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Server & Operations Commands:")
	fmt.Fprintln(w, "  serve        Start the sharing server and admin listener")
	fmt.Fprintln(w, "  migrate      Apply pending database migrations and verify FTS5")
	fmt.Fprintln(w, "  migrate-data Migrate SQLite/local blobs to PostgreSQL/S3 with verification")
	fmt.Fprintln(w, "  backup       Create a VACUUM INTO database backup and blob manifest")
	fmt.Fprintln(w, "  restore      Restore database and blobs from a backup")
	fmt.Fprintln(w, "  user         Manage local users (user create)")
	fmt.Fprintln(w, "  doctor       Print redacted config and optionally verify database health")
	fmt.Fprintln(w, "  version      Print build version")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Run 'metis <command> --help' for command flags.")
}

func printMigrateDataSkill(w io.Writer) {
	_, _ = io.WriteString(w, "\n### 8. Migrate Data to PostgreSQL & S3 (`metis migrate-data`)\n\n```sh\n# Dry-run SQLite -> PostgreSQL and local blobs -> S3 migration\nmetis migrate-data \\\n  --from-sqlite /var/lib/metis/metis.db \\\n  --to-postgres \"$METIS_DB_URL\" \\\n  --from-blobs /var/lib/metis/blobs \\\n  --to-s3-endpoint https://s3.internal:9000 \\\n  --to-s3-bucket metis-blobs \\\n  --to-s3-access-key \"$AWS_ACCESS_KEY_ID\" \\\n  --to-s3-secret-key \"$AWS_SECRET_ACCESS_KEY\" \\\n  --dry-run\n```\n")
}

func loadServerConfig(args []string, getenv func(string) string, defaultMode config.Mode) (config.Config, error) {
	hasMode := false
	for _, a := range args {
		if a == "--mode" || a == "-mode" || strings.HasPrefix(a, "--mode=") || strings.HasPrefix(a, "-mode=") {
			hasMode = true
			break
		}
	}
	if !hasMode && getenv("METIS_MODE") == "" && defaultMode != "" {
		args = append([]string{"--mode=" + string(defaultMode)}, args...)
	}
	return config.Load(args, getenv, "")
}

func stripFlag(args []string, name string) (bool, []string) {
	found := false
	filtered := make([]string, 0, len(args))
	for _, a := range args {
		if a == "--"+name || a == "-"+name || a == "--"+name+"=true" || a == "-"+name+"=true" {
			found = true
			continue
		}
		filtered = append(filtered, a)
	}
	return found, filtered
}

func runServe(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := newServeFlagSet(stderr)
	if helpRequested(args, fs, stdout) || helpWordRequested(args, fs, stdout) {
		return 0
	}
	if err := checkKnownFlags(fs, args); err != nil {
		fmt.Fprintf(stderr, "serve: %v\n\n", err)
		printFlagUsage(stderr, fs)
		return 2
	}

	noMigrate, cleanArgs := stripFlag(args, "no-migrate")
	cfg, err := loadServerConfig(cleanArgs, getenv, config.ModeServer)
	if err != nil {
		fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var application *app.App
	if cfg.Mode == config.ModeStandalone {
		application, err = app.NewStandaloneApp(ctx, cfg, app.Options{
			Build:     version,
			Commit:    commit,
			NoMigrate: noMigrate,
		})
		if err != nil {
			fmt.Fprintf(stderr, "startup error: %v\n", err)
			return 1
		}
		defer application.Close(context.Background())
		fmt.Fprintln(stdout, "metis initialized in standalone mode (zero TCP ports)")
		<-ctx.Done()
		return 0
	}

	application, err = app.NewServerApp(ctx, cfg, app.Options{
		Build:     version,
		Commit:    commit,
		NoMigrate: noMigrate,
	})
	if err != nil {
		fmt.Fprintf(stderr, "startup error: %v\n", err)
		return 1
	}

	if err := application.Run(ctx); err != nil {
		fmt.Fprintf(stderr, "server error: %v\n", err)
		return 1
	}
	return 0
}

func runMigrate(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := newMigrateFlagSet(stderr)
	if helpRequested(args, fs, stdout) || helpWordRequested(args, fs, stdout) {
		return 0
	}
	if err := checkKnownFlags(fs, args); err != nil {
		fmt.Fprintf(stderr, "migrate: %v\n\n", err)
		printFlagUsage(stderr, fs)
		return 2
	}

	cfg, err := loadServerConfig(args, getenv, config.ModeStandalone)
	if err != nil {
		fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}

	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DataDir, cfg.DBPath(), store.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "migrate error: %v\n", err)
		return 1
	}
	defer st.Close()

	if err := st.VerifyMigrationChecksums(ctx); err != nil {
		fmt.Fprintf(stderr, "checksum verify error: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "migrations applied and verified at %s\n", cfg.DBPath())
	return 0
}

func runBackup(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := newBackupFlagSet(stderr)
	if helpRequested(args, fs, stdout) || helpWordRequested(args, fs, stdout) {
		return 0
	}
	if err := checkKnownFlags(fs, args); err != nil {
		fmt.Fprintf(stderr, "backup: %v\n\n", err)
		printFlagUsage(stderr, fs)
		return 2
	}

	// Extract --dest and --encrypt before passing remaining args to config.Load
	var destVal string
	var encryptFlag bool
	var cfgArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--dest=") {
			destVal = strings.TrimPrefix(a, "--dest=")
		} else if a == "--dest" && i+1 < len(args) {
			destVal = args[i+1]
			i++
		} else if a == "--encrypt" || a == "--encrypt=true" {
			encryptFlag = true
		} else if a == "--encrypt=false" {
			encryptFlag = false
		} else {
			cfgArgs = append(cfgArgs, a)
		}
	}

	cfg, err := loadServerConfig(cfgArgs, getenv, config.ModeStandalone)
	if err != nil {
		fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}
	if store.DetectDialect(cfg.DBURL) == store.DialectPostgres {
		fmt.Fprintln(stderr, "backup error: sqlite VACUUM INTO snapshot is not supported for PostgreSQL; use pg_dump or WAL archiving instead")
		return 2
	}

	if destVal == "" {
		destVal = filepath.Join(cfg.DataDir, "backups", time.Now().UTC().Format("20060102T150405Z"))
	}

	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DataDir, cfg.DBPath(), store.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "store open error: %v\n", err)
		return 1
	}
	defer st.Close()

	manifest, err := st.Backup(ctx, destVal)
	if err != nil {
		fmt.Fprintf(stderr, "backup error: %v\n", err)
		return 1
	}

	if encryptFlag || cfg.BackupEncryptionKey != "" || cfg.BackupAgeRecipient != "" {
		backupKey := cfg.BackupEncryptionKey
		if backupKey == "" {
			backupKey = cfg.SecretKey
		}
		if backupKey == "" && cfg.BackupAgeRecipient == "" {
			fmt.Fprintln(stderr, "backup encryption requires METIS_BACKUP_ENCRYPTION_KEY, --backup-encryption-key, METIS_SECRET_KEY, or METIS_BACKUP_AGE_RECIPIENT")
			return 2
		}
		snapPath := filepath.Join(destVal, manifest.DBFile)
		encPath, cipherName, encSum, err := store.EncryptBackupFile(ctx, snapPath, backupKey, cfg.BackupAgeRecipient)
		if err != nil {
			fmt.Fprintf(stderr, "backup encrypt error: %v\n", err)
			return 1
		}
		manifest.Encrypted = true
		manifest.Cipher = cipherName
		manifest.EncryptedFile = filepath.Base(encPath)
		manifest.EncryptedSHA256 = encSum
		if err := store.WriteBackupManifestFiles(destVal, store.SnapshotManifestPath(snapPath), manifest); err != nil {
			fmt.Fprintf(stderr, "backup manifest update error: %v\n", err)
			return 1
		}
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(manifest)
	return 0
}

func runRestore(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbFile := fs.String("db", "", "path to backup database file (.db, .db.enc, or .db.age)")
	blobsDir := fs.String("blobs", "", "optional path to backup blobs directory")
	targetDir := fs.String("target", "", "target data directory")
	decrypt := fs.Bool("decrypt", false, "decrypt an encrypted (.db.enc or .db.age) backup before restoring")
	keyVal := fs.String("key", "", "decryption key for XChaCha20-Poly1305 (.db.enc) backups (or use --key-file / METIS_BACKUP_ENCRYPTION_KEY)")
	keyFile := fs.String("key-file", "", "path to file containing decryption key for .db.enc backups")
	ageIdentity := fs.String("age-identity", "", "path to age identity file for .db.age backups")
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis restore --db <file> [--blobs <dir>] --target <dir> [flags]",
			"Restore a database snapshot (optionally encrypted) and blobs, then verify the restored database.")
	}

	if helpRequested(args, fs, stdout) || helpWordRequested(args, fs, stdout) {
		return 0
	}
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if *dbFile == "" || *targetDir == "" {
		fmt.Fprintln(stderr, "usage: metis restore --db <file> [--blobs <dir>] --target <dir> [--decrypt] [--key <key>|--key-file <path>] [--age-identity <path>]")
		return 2
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(*targetDir)), "postgres://") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(*targetDir)), "postgresql://") ||
		(getenv != nil && store.DetectDialect(getenv("METIS_DB_URL")) == store.DialectPostgres) {
		fmt.Fprintln(stderr, "restore error: metis restore is for SQLite snapshots; PostgreSQL deployments must restore with pg_restore or WAL recovery")
		return 2
	}

	key := strings.TrimSpace(*keyVal)
	if key == "" && strings.TrimSpace(*keyFile) != "" {
		b, err := os.ReadFile(strings.TrimSpace(*keyFile))
		if err != nil {
			fmt.Fprintf(stderr, "read key-file error: %v\n", err)
			return 1
		}
		key = strings.TrimSpace(string(b))
	}
	if key == "" && getenv != nil {
		if envKey := strings.TrimSpace(getenv("METIS_BACKUP_ENCRYPTION_KEY")); envKey != "" {
			key = envKey
		} else if envSecret := strings.TrimSpace(getenv("METIS_SECRET_KEY")); envSecret != "" {
			key = envSecret
		}
	}
	needsDecrypt := *decrypt || strings.HasSuffix(*dbFile, ".enc") || strings.HasSuffix(*dbFile, ".age")
	if needsDecrypt && strings.HasSuffix(*dbFile, ".age") && strings.TrimSpace(*ageIdentity) == "" {
		fmt.Fprintln(stderr, "restore error: --age-identity is required to decrypt .age backups")
		return 2
	}
	if needsDecrypt && !strings.HasSuffix(*dbFile, ".age") && key == "" {
		fmt.Fprintln(stderr, "restore error: decryption key required (--key, --key-file, or METIS_BACKUP_ENCRYPTION_KEY)")
		return 2
	}

	if err := store.RestoreWithKey(*dbFile, *blobsDir, *targetDir, key, strings.TrimSpace(*ageIdentity)); err != nil {
		fmt.Fprintf(stderr, "restore error: %v\n", err)
		return 1
	}

	ctx := context.Background()
	st, err := store.Open(ctx, *targetDir, filepath.Join(*targetDir, "metis.db"), store.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "post-restore open error: %v\n", err)
		return 1
	}
	defer st.Close()

	report, err := st.DoctorVerify(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "post-restore verify error: %v\n", err)
		return 1
	}
	if !report.IntegrityOK || !report.ChecksumsOK || !report.FTS5OK || !report.AuditChainOK {
		fmt.Fprintf(stderr, "post-restore verification failed: %s\n", report.ErrorDetails)
		return 1
	}

	fmt.Fprintf(stdout, "restored and verified database at %s\n", *targetDir)
	return 0
}

func runUser(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	const userUsage = "usage: metis user create --email <email> --name <name> --password <password> [--admin] [--data-dir <dir>] [--db-url <url>]"
	if len(args) == 0 {
		fmt.Fprintln(stderr, userUsage)
		return 2
	}
	if isHelpArg(args[0]) || (len(args) == 1 && args[0] == "help") {
		printUserUsage(stdout)
		return 0
	}
	if args[0] != "create" {
		fmt.Fprintln(stderr, userUsage)
		return 2
	}

	fs := flag.NewFlagSet("user create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := fs.String("email", "", "user email")
	name := fs.String("name", "", "display name")
	password := fs.String("password", "", "user password")
	isAdmin := fs.Bool("admin", false, "grant instance admin")
	dataDir := fs.String("data-dir", "", "data directory")
	dbURL := fs.String("db-url", "", "database path/url")
	wsSlug := fs.String("workspace", "", "optional workspace slug to create for this user")
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis user create --email <email> --name <name> --password <password> [flags]",
			"Create a verified local user and optionally their first workspace.")
	}

	if helpRequested(args[1:], fs, stdout) || helpWordRequested(args[1:], fs, stdout) {
		return 0
	}
	if err := fs.Parse(args[1:]); err != nil {
		return parseExit(err)
	}
	if *email == "" || *name == "" || *password == "" {
		fmt.Fprintln(stderr, "--email, --name, and --password are required")
		return 2
	}

	var cfgArgs []string
	if *dataDir != "" {
		cfgArgs = append(cfgArgs, "--data-dir="+*dataDir)
	}
	if *dbURL != "" {
		cfgArgs = append(cfgArgs, "--db-url="+*dbURL)
	}
	cfg, err := loadServerConfig(cfgArgs, getenv, config.ModeStandalone)
	if err != nil {
		fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}

	ctx := context.Background()
	hash, err := auth.HashPassword(ctx, *password)
	if err != nil {
		fmt.Fprintf(stderr, "password error: %v\n", err)
		return 1
	}

	st, err := store.Open(ctx, cfg.DataDir, cfg.DBPath(), store.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "store open error: %v\n", err)
		return 1
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, *email, hash, *name, *isAdmin)
	if err != nil {
		fmt.Fprintf(stderr, "create user error: %v\n", err)
		return 1
	}
	if err := st.VerifyUserEmail(ctx, u.ID, time.Now().UTC()); err != nil {
		fmt.Fprintf(stderr, "verify user error: %v\n", err)
		return 1
	}
	if *wsSlug != "" {
		if _, err := st.CreateWorkspace(ctx, *wsSlug, *name+" Workspace", u.ID); err != nil {
			fmt.Fprintf(stderr, "create workspace error: %v\n", err)
			return 1
		}
	}

	fmt.Fprintf(stdout, "created user id=%s email=%s admin=%t\n", u.ID, u.Email, u.IsInstanceAdmin)
	return 0
}

func runDoctor(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := newDoctorFlagSet(stderr)
	if helpRequested(args, fs, stdout) || helpWordRequested(args, fs, stdout) {
		return 0
	}
	if err := checkKnownFlags(fs, args); err != nil {
		fmt.Fprintf(stderr, "doctor: %v\n\n", err)
		printFlagUsage(stderr, fs)
		return 2
	}

	verify, cleanArgs := stripFlag(args, "verify")
	cfg, err := loadServerConfig(cleanArgs, getenv, config.ModeStandalone)
	if err != nil {
		fmt.Fprintf(stderr, "config invalid: %v\n", err)
		return 1
	}

	redacted := cfg.Redacted()
	keys := make([]string, 0, len(redacted))
	for k := range redacted {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	fmt.Fprintln(stdout, "Effective configuration (secrets redacted):")
	for _, k := range keys {
		fmt.Fprintf(stdout, "  %s=%s\n", k, redacted[k])
	}

	if !verify {
		return 0
	}

	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DataDir, cfg.DBPath(), store.Options{NoMigrate: true})
	if err != nil {
		fmt.Fprintf(stderr, "doctor store open error: %v\n", err)
		return 1
	}
	defer st.Close()

	report, err := st.DoctorVerify(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "doctor verify error: %v\n", err)
		return 1
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(report)

	if !report.IntegrityOK || !report.ChecksumsOK || !report.SchemaOK || !report.FTS5OK || !report.AuditChainOK {
		if !errors.Is(err, nil) {
			fmt.Fprintf(stderr, "doctor failed: %v\n", err)
		} else {
			fmt.Fprintf(stderr, "doctor failed: %s\n", report.ErrorDetails)
		}
		return 1
	}
	return 0
}
