package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/store"
)

type migrateDataConfig struct {
	fromSQLite    string
	toPostgres    string
	fromBlobs     string
	toS3Endpoint  string
	toS3Bucket    string
	toS3Region    string
	toS3AccessKey string
	toS3SecretKey string
	toS3Prefix    string
	toS3PathStyle bool
	dryRun        bool
	resume        bool
}

type tableCopySpec struct {
	name            string
	orderBy         string
	deferCollection bool
	optional        bool
}

var canonicalMigrationTables = []tableCopySpec{
	{name: "app_user"},
	{name: "workspace"},
	{name: "membership"},
	{name: "session"},
	{name: "oauth_client"},
	{name: "oauth_auth_code"},
	{name: "oauth_token"},
	{name: "remote_connection"},
	{name: "email_verification_token"},
	{name: "password_reset_token"},
	{name: "page", orderBy: "depth ASC, id ASC", deferCollection: true},
	{name: "collection"},
	{name: "page_acl"},
	{name: "page_slug_alias"},
	{name: "page_link"},
	{name: "user_page_state"},
	{name: "page_watch", optional: true},
	{name: "property"},
	{name: "view"},
	{name: "view_config"},
	{name: "row_values"},
	{name: "block", orderBy: "depth ASC, id ASC"},
	{name: "block_revision"},
	{name: "thread"},
	{name: "comment"},
	{name: "access_request"},
	{name: "notification"},
	{name: "file"},
	{name: "share_link"},
	{name: "workspace_invite"},
	{name: "audit_event", orderBy: "created_at ASC, id ASC"},
	{name: "audit_checkpoint"},
	{name: "idempotency_key"},
	{name: "job"},
	{name: "lease"},
}

func newMigrateDataFlagSet(out io.Writer, cfg *migrateDataConfig) *flag.FlagSet {
	fs := flag.NewFlagSet("migrate-data", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&cfg.fromSQLite, "from-sqlite", "", "source SQLite database path")
	fs.StringVar(&cfg.toPostgres, "to-postgres", "", "target PostgreSQL connection URL (postgres:// or postgresql://)")
	fs.StringVar(&cfg.fromBlobs, "from-blobs", "", "source local blobs directory")
	fs.StringVar(&cfg.toS3Endpoint, "to-s3-endpoint", "", "target S3-compatible endpoint URL")
	fs.StringVar(&cfg.toS3Bucket, "to-s3-bucket", "", "target S3 bucket name")
	fs.StringVar(&cfg.toS3Region, "to-s3-region", "us-east-1", "target S3 region")
	fs.StringVar(&cfg.toS3AccessKey, "to-s3-access-key", "", "target S3 access key")
	fs.StringVar(&cfg.toS3SecretKey, "to-s3-secret-key", "", "target S3 secret key")
	fs.StringVar(&cfg.toS3Prefix, "to-s3-prefix", "", "optional target S3 object key prefix")
	fs.BoolVar(&cfg.toS3PathStyle, "to-s3-path-style", true, "use path-style S3 URLs")
	fs.BoolVar(&cfg.dryRun, "dry-run", false, "validate inputs and report planned counts without mutating targets")
	fs.BoolVar(&cfg.resume, "resume", false, "resume an interrupted migration (skip empty-target check, use ON CONFLICT DO NOTHING, and skip already-verified S3 blobs)")
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs,
			"metis migrate-data [--from-sqlite <path> --to-postgres <url>] [--from-blobs <dir> --to-s3-endpoint <url> --to-s3-bucket <bucket> --to-s3-access-key <ak> --to-s3-secret-key <sk>] [flags]",
			"Migrate canonical data from SQLite to PostgreSQL and/or local blobs to an S3-compatible bucket with row-count and SHA-256 content verification.")
	}
	return fs
}

func runMigrateData(args []string, stdout, stderr io.Writer, _ func(string) string) int {
	var cfg migrateDataConfig
	fs := newMigrateDataFlagSet(stderr, &cfg)
	if helpRequested(args, fs, stdout) || helpWordRequested(args, fs, stdout) {
		return 0
	}
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "migrate-data: unexpected positional arguments: %v\n", fs.Args())
		printFlagUsage(stderr, fs)
		return 2
	}

	hasDB := cfg.fromSQLite != "" || cfg.toPostgres != ""
	hasBlobs := cfg.fromBlobs != "" || cfg.toS3Endpoint != ""
	if !hasDB && !hasBlobs {
		fmt.Fprintln(stderr, "migrate-data: specify --from-sqlite/--to-postgres and/or --from-blobs/--to-s3-endpoint")
		printFlagUsage(stderr, fs)
		return 2
	}
	if hasDB && (strings.TrimSpace(cfg.fromSQLite) == "" || strings.TrimSpace(cfg.toPostgres) == "") {
		fmt.Fprintln(stderr, "migrate-data: both --from-sqlite and --to-postgres are required for database migration")
		return 2
	}
	if hasDB && store.DetectDialect(cfg.toPostgres) != store.DialectPostgres {
		fmt.Fprintln(stderr, "migrate-data: --to-postgres must be a postgres:// or postgresql:// URL")
		return 2
	}
	if hasBlobs && (strings.TrimSpace(cfg.fromBlobs) == "" || strings.TrimSpace(cfg.toS3Endpoint) == "") {
		fmt.Fprintln(stderr, "migrate-data: both --from-blobs and --to-s3-endpoint are required for blob migration")
		return 2
	}

	var s3Backend *blob.S3Backend
	if hasBlobs {
		var err error
		s3Backend, err = blob.NewS3Backend(blob.S3Config{
			Endpoint:  cfg.toS3Endpoint,
			Bucket:    cfg.toS3Bucket,
			Region:    cfg.toS3Region,
			AccessKey: cfg.toS3AccessKey,
			SecretKey: cfg.toS3SecretKey,
			Prefix:    cfg.toS3Prefix,
			PathStyle: cfg.toS3PathStyle,
		})
		if err != nil {
			fmt.Fprintf(stderr, "migrate-data: invalid S3 configuration: %v\n", err)
			return 2
		}
	}

	ctx := context.Background()
	if hasDB {
		counts, err := migrateSQLiteToPostgres(ctx, cfg.fromSQLite, cfg.toPostgres, cfg.dryRun, cfg.resume)
		if err != nil {
			fmt.Fprintf(stderr, "migrate-data database error: %v\n", err)
			return 1
		}
		var totalRows int64
		for _, tc := range counts {
			totalRows += tc.rows
		}
		if cfg.dryRun {
			fmt.Fprintf(stdout, "dry-run database: %d tables inspected (%d source rows)\n", len(counts), totalRows)
			for _, tc := range counts {
				fmt.Fprintf(stdout, "  %-26s %d rows\n", tc.table, tc.rows)
			}
		} else {
			fmt.Fprintf(stdout, "migrated database: %d tables sha256-verified (%d rows processed)\n", len(counts), totalRows)
			for _, tc := range counts {
				shortHash := tc.sha256
				if len(shortHash) > 12 {
					shortHash = shortHash[:12]
				}
				fmt.Fprintf(stdout, "  %-26s %d rows (sha256:%s)\n", tc.table, tc.rows, shortHash)
			}
		}
	}

	if hasBlobs {
		blobCount, totalBytes, err := migrateLocalBlobsToS3(ctx, cfg.fromBlobs, s3Backend, cfg.dryRun, cfg.resume)
		if err != nil {
			fmt.Fprintf(stderr, "migrate-data blobs error: %v\n", err)
			return 1
		}
		if cfg.dryRun {
			fmt.Fprintf(stdout, "dry-run blobs: %d objects (%d bytes) ready to copy\n", blobCount, totalBytes)
		} else {
			fmt.Fprintf(stdout, "migrated blobs: %d objects sha256-verified (%d bytes)\n", blobCount, totalBytes)
		}
	}

	return 0
}

type tableRowCount struct {
	table  string
	rows   int64
	sha256 string
}

type verifiedTableMeta struct {
	spec    tableCopySpec
	cols    []string
	pgCols  map[string]string
	rows    int64
	allCols []string
}

func migrateSQLiteToPostgres(ctx context.Context, sqlitePath, pgDSN string, dryRun, resume bool) ([]tableRowCount, error) {
	info, err := os.Stat(sqlitePath)
	if err != nil {
		return nil, fmt.Errorf("stat source sqlite %s: %w", sqlitePath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("source sqlite %s is a directory", sqlitePath)
	}

	srcStore, err := store.Open(ctx, filepath.Dir(sqlitePath), sqlitePath, store.Options{
		NoLock:    true,
		NoMigrate: true,
	})
	if err != nil {
		return nil, fmt.Errorf("open source sqlite: %w", err)
	}
	defer srcStore.Close()

	pgStore, err := store.Open(ctx, "", pgDSN, store.Options{NoMigrate: dryRun})
	if err != nil {
		return nil, fmt.Errorf("open target postgres: %w", err)
	}
	defer pgStore.Close()

	if !dryRun && !resume {
		var userCount, wsCount int64
		if err := pgStore.Reader().QueryRowContext(ctx, "SELECT COUNT(*) FROM app_user;").Scan(&userCount); err != nil {
			return nil, fmt.Errorf("check target app_user count: %w", err)
		}
		if err := pgStore.Reader().QueryRowContext(ctx, "SELECT COUNT(*) FROM workspace;").Scan(&wsCount); err != nil {
			return nil, fmt.Errorf("check target workspace count: %w", err)
		}
		if userCount+wsCount != 0 {
			return nil, fmt.Errorf("target postgres database is not empty (app_user=%d, workspace=%d); pass --resume to resume an interrupted migration", userCount, wsCount)
		}
	}

	var results []tableRowCount
	if dryRun {
		for _, spec := range canonicalMigrationTables {
			exists, err := sqliteTableExists(ctx, srcStore.Reader(), spec.name)
			if err != nil {
				return nil, err
			}
			if !exists {
				if spec.optional {
					continue
				}
				return nil, fmt.Errorf("source sqlite missing table %q", spec.name)
			}
			var cnt int64
			if err := srcStore.Reader().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoteIdent(spec.name)+";").Scan(&cnt); err != nil {
				return nil, fmt.Errorf("count source %s: %w", spec.name, err)
			}
			results = append(results, tableRowCount{table: spec.name, rows: cnt})
		}
		return results, nil
	}

	type deferredPageCollection struct {
		pageID       string
		collectionID string
	}
	var deferredPages []deferredPageCollection
	var verifyList []verifiedTableMeta

	err = pgStore.WithTx(ctx, func(tx *sql.Tx) error {
		for _, spec := range canonicalMigrationTables {
			srcExists, err := sqliteTableExists(ctx, srcStore.Reader(), spec.name)
			if err != nil {
				return err
			}
			pgExists, err := pgTableExists(ctx, tx, spec.name)
			if err != nil {
				return err
			}
			if !srcExists || !pgExists {
				if spec.optional {
					continue
				}
				return fmt.Errorf("table %q missing (sqlite=%t postgres=%t)", spec.name, srcExists, pgExists)
			}

			srcCols, err := sqliteTableColumns(ctx, srcStore.Reader(), spec.name)
			if err != nil {
				return err
			}
			pgCols, err := pgTableColumns(ctx, tx, spec.name)
			if err != nil {
				return err
			}

			var cols []string
			var allCols []string
			hasCollectionID := false
			for _, col := range srcCols {
				dt, ok := pgCols[col]
				if !ok || dt == "tsvector" {
					continue
				}
				allCols = append(allCols, col)
				if spec.deferCollection && col == "collection_id" {
					hasCollectionID = true
					continue
				}
				cols = append(cols, col)
			}
			if len(cols) == 0 {
				return fmt.Errorf("no common columns found for table %q", spec.name)
			}

			copied, err := copyTableRows(ctx, srcStore.Reader(), tx, spec, cols, pgCols, resume)
			if err != nil {
				return fmt.Errorf("copy table %s: %w", spec.name, err)
			}

			if spec.deferCollection && hasCollectionID {
				pRows, err := srcStore.Reader().QueryContext(ctx, "SELECT id, collection_id FROM page WHERE collection_id IS NOT NULL;")
				if err != nil {
					return fmt.Errorf("read deferred page collection_id: %w", err)
				}
				for pRows.Next() {
					var pid, cid string
					if err := pRows.Scan(&pid, &cid); err != nil {
						_ = pRows.Close()
						return err
					}
					deferredPages = append(deferredPages, deferredPageCollection{pageID: pid, collectionID: cid})
				}
				if err := pRows.Err(); err != nil {
					_ = pRows.Close()
					return err
				}
				_ = pRows.Close()
			}

			if spec.name == "collection" && len(deferredPages) > 0 {
				for _, dp := range deferredPages {
					if _, err := tx.ExecContext(ctx, "UPDATE page SET collection_id = $1 WHERE id = $2;", dp.collectionID, dp.pageID); err != nil {
						return fmt.Errorf("restore page.collection_id for page %s: %w", dp.pageID, err)
					}
				}
			}

			verifyList = append(verifyList, verifiedTableMeta{
				spec:    spec,
				cols:    cols,
				pgCols:  pgCols,
				rows:    copied,
				allCols: allCols,
			})
		}

		// Populate PostgreSQL tsvector FTS columns for all migrated blocks and pages.
		if _, err := tx.ExecContext(ctx, `
			UPDATE block
			SET search = to_tsvector('english', coalesce(plain_text, ''))
			WHERE deleted_at IS NULL;`); err != nil {
			return fmt.Errorf("populate block tsvector: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE page p
			SET search = setweight(to_tsvector('english', coalesce(p.title, '')), 'A') ||
				setweight(to_tsvector('english', coalesce((
					SELECT string_agg(b.plain_text, E'\n')
					FROM block b
					WHERE b.page_id = p.id AND b.deleted_at IS NULL AND b.plain_text <> ''
				), '')), 'B')
			WHERE p.deleted_at IS NULL AND p.archived_at IS NULL;`); err != nil {
			return fmt.Errorf("populate page tsvector: %w", err)
		}

		// Verify row count AND deterministic SHA-256 content parity for every copied table.
		for _, meta := range verifyList {
			srcCnt, srcHash, err := computeTableContentHash(ctx, srcStore.Reader(), meta.spec.name, meta.allCols, meta.pgCols)
			if err != nil {
				return fmt.Errorf("hash source %s: %w", meta.spec.name, err)
			}
			dstCnt, dstHash, err := computeTableContentHash(ctx, tx, meta.spec.name, meta.allCols, meta.pgCols)
			if err != nil {
				return fmt.Errorf("hash target %s: %w", meta.spec.name, err)
			}
			if srcCnt != dstCnt || srcHash != dstHash {
				return fmt.Errorf("content parity mismatch on %s: sqlite=(rows=%d sha256=%s) postgres=(rows=%d sha256=%s)",
					meta.spec.name, srcCnt, srcHash, dstCnt, dstHash)
			}
			results = append(results, tableRowCount{
				table:  meta.spec.name,
				rows:   dstCnt,
				sha256: dstHash,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func copyTableRows(ctx context.Context, src *sql.DB, tx *sql.Tx, spec tableCopySpec, cols []string, pgTypes map[string]string, resume bool) (int64, error) {
	if !isSafeSQLIdent(spec.name) {
		return 0, fmt.Errorf("invalid table identifier %q", spec.name)
	}
	quotedCols := make([]string, len(cols))
	placeholders := make([]string, len(cols))
	for i, c := range cols {
		if !isSafeSQLIdent(c) {
			return 0, fmt.Errorf("invalid column identifier %q on %s", c, spec.name)
		}
		quotedCols[i] = quoteIdent(c)
		placeholders[i] = "$" + strconv.Itoa(i+1)
	}

	// #nosec G202 -- table/column identifiers come from hardcoded tableCopySpec / schema introspection and pass isSafeSQLIdent; values use parameters
	selectSQL := "SELECT " + strings.Join(quotedCols, ", ") + " FROM " + quoteIdent(spec.name)
	if spec.orderBy != "" {
		selectSQL += " ORDER BY " + spec.orderBy
	}
	selectSQL += ";"

	conflictClause := ""
	if resume {
		conflictClause = " ON CONFLICT DO NOTHING"
	}
	// #nosec G202 -- table/column identifiers pass isSafeSQLIdent; all row values are bound via $1..$N
	insertSQL := "INSERT INTO " + quoteIdent(spec.name) + " (" + strings.Join(quotedCols, ", ") + ") VALUES (" + strings.Join(placeholders, ", ") + ")" + conflictClause + ";"

	rows, err := src.QueryContext(ctx, selectSQL)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	stmt, err := tx.PrepareContext(ctx, insertSQL)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}

	var count int64
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return 0, err
		}
		args := make([]any, len(cols))
		for i, c := range cols {
			args[i] = convertSQLiteValForPG(vals[i], pgTypes[c])
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			return 0, err
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return count, nil
}

func convertSQLiteValForPG(v any, pgType string) any {
	if v == nil {
		return nil
	}
	if pgType == "boolean" {
		switch x := v.(type) {
		case bool:
			return x
		case int64:
			return x != 0
		case float64:
			return x != 0
		case []byte:
			s := strings.ToLower(strings.TrimSpace(string(x)))
			return s == "1" || s == "true" || s == "t"
		case string:
			s := strings.ToLower(strings.TrimSpace(x))
			return s == "1" || s == "true" || s == "t"
		}
	}
	if pgType == "bytea" {
		if s, ok := v.(string); ok {
			return []byte(s)
		}
	}
	if b, ok := v.([]byte); ok && pgType != "bytea" {
		return string(b)
	}
	return v
}

func sqliteTableExists(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name = ?;", name).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

func pgTableExists(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = $1;`, name).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

func sqliteTableColumns(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+quoteIdent(table)+");")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func pgTableColumns(ctx context.Context, tx *sql.Tx, table string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT column_name, data_type
		FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = $1;`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := make(map[string]string)
	for rows.Next() {
		var name, dataType string
		if err := rows.Scan(&name, &dataType); err != nil {
			return nil, err
		}
		cols[name] = strings.ToLower(dataType)
	}
	return cols, rows.Err()
}

func isSafeSQLIdent(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' || (i > 0 && ch >= '0' && ch <= '9') {
			continue
		}
		return false
	}
	return true
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

type rowQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func computeTableContentHash(ctx context.Context, q rowQueryer, table string, cols []string, pgTypes map[string]string) (int64, string, error) {
	if !isSafeSQLIdent(table) {
		return 0, "", fmt.Errorf("invalid table identifier %q", table)
	}
	sortedCols := append([]string(nil), cols...)
	sort.Strings(sortedCols)
	quotedCols := make([]string, len(sortedCols))
	for i, c := range sortedCols {
		if !isSafeSQLIdent(c) {
			return 0, "", fmt.Errorf("invalid column identifier %q on %s", c, table)
		}
		quotedCols[i] = quoteIdent(c)
	}

	// #nosec G202 -- table/column identifiers pass isSafeSQLIdent
	querySQL := "SELECT " + strings.Join(quotedCols, ", ") + " FROM " + quoteIdent(table) + ";"
	rows, err := q.QueryContext(ctx, querySQL)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()

	vals := make([]any, len(sortedCols))
	ptrs := make([]any, len(sortedCols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}

	var rowDigests [][sha256.Size]byte
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return 0, "", err
		}
		h := sha256.New()
		for i, col := range sortedCols {
			_, _ = io.WriteString(h, col)
			_, _ = io.WriteString(h, "=")
			_, _ = io.WriteString(h, canonicalizeMigrationValue(vals[i], pgTypes[col]))
			_, _ = h.Write([]byte{0})
		}
		var sum [sha256.Size]byte
		copy(sum[:], h.Sum(nil))
		rowDigests = append(rowDigests, sum)
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}

	sort.Slice(rowDigests, func(i, j int) bool {
		return bytes.Compare(rowDigests[i][:], rowDigests[j][:]) < 0
	})
	agg := sha256.New()
	_, _ = fmt.Fprintf(agg, "%s:%d:", table, len(rowDigests))
	for i := range rowDigests {
		_, _ = agg.Write(rowDigests[i][:])
	}
	return int64(len(rowDigests)), hex.EncodeToString(agg.Sum(nil)), nil
}

func canonicalizeMigrationValue(v any, pgType string) string {
	if v == nil {
		return "<NULL>"
	}
	switch {
	case pgType == "boolean":
		b, ok := convertSQLiteValForPG(v, "boolean").(bool)
		if ok {
			if b {
				return "bool:true"
			}
			return "bool:false"
		}
	case pgType == "bytea":
		if b, ok := v.([]byte); ok {
			return "bytes:" + hex.EncodeToString(b)
		}
		if s, ok := v.(string); ok {
			return "bytes:" + hex.EncodeToString([]byte(s))
		}
	case pgType == "jsonb" || pgType == "json":
		var raw []byte
		switch x := v.(type) {
		case []byte:
			raw = x
		case string:
			raw = []byte(x)
		}
		if len(raw) > 0 {
			var decoded any
			if err := json.Unmarshal(raw, &decoded); err == nil {
				if canon, merr := json.Marshal(decoded); merr == nil {
					return "json:" + string(canon)
				}
			}
		}
	case strings.Contains(pgType, "timestamp"):
		switch x := v.(type) {
		case time.Time:
			return "ts:" + x.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
		case []byte:
			if t, ok := parseMigrationTimestamp(string(x)); ok {
				return "ts:" + t.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
			}
		case string:
			if t, ok := parseMigrationTimestamp(x); ok {
				return "ts:" + t.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
			}
		}
	}

	switch x := v.(type) {
	case time.Time:
		return "ts:" + x.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	case []byte:
		return "str:" + string(x)
	case string:
		return "str:" + x
	case int64:
		return "int:" + strconv.FormatInt(x, 10)
	case int:
		return "int:" + strconv.Itoa(x)
	case float64:
		return "flt:" + strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		if x {
			return "bool:true"
		}
		return "bool:false"
	default:
		return fmt.Sprintf("other:%v", x)
	}
}

func parseMigrationTimestamp(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.000Z",
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, trimmed); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func migrateLocalBlobsToS3(ctx context.Context, fromBlobs string, s3Backend *blob.S3Backend, dryRun, resume bool) (int, int64, error) {
	info, err := os.Stat(fromBlobs)
	if err != nil {
		return 0, 0, fmt.Errorf("stat source blobs dir %s: %w", fromBlobs, err)
	}
	if !info.IsDir() {
		return 0, 0, fmt.Errorf("source blobs path %s is not a directory", fromBlobs)
	}

	localBackend, err := blob.NewLocalFSBackend(fromBlobs)
	if err != nil {
		return 0, 0, fmt.Errorf("open local blob backend: %w", err)
	}

	keys, err := listLocalBlobKeys(localBackend.RootDir())
	if err != nil {
		return 0, 0, fmt.Errorf("list local blobs: %w", err)
	}

	var totalBytes int64
	for _, key := range keys {
		rc, objInfo, err := localBackend.Open(ctx, key)
		if err != nil {
			return 0, 0, fmt.Errorf("open local blob %q: %w", key, err)
		}
		if dryRun {
			_ = rc.Close()
			totalBytes += objInfo.Size
			continue
		}

		localSHA, _, hashErr := hashStreamAndRewind(rc)
		if hashErr != nil {
			_ = rc.Close()
			return 0, 0, fmt.Errorf("hash local blob %q: %w", key, hashErr)
		}

		if resume {
			if existingRC, existingInfo, oerr := s3Backend.Open(ctx, key); oerr == nil {
				s3SHA, _, s3HashErr := hashStreamAndRewind(existingRC)
				_ = existingRC.Close()
				if s3HashErr == nil && existingInfo.Size == objInfo.Size && s3SHA == localSHA {
					_ = rc.Close()
					totalBytes += objInfo.Size
					continue
				}
			}
		}

		written, putErr := s3Backend.Put(ctx, key, rc)
		closeErr := rc.Close()
		if putErr != nil {
			return 0, 0, fmt.Errorf("upload blob %q to s3: %w", key, putErr)
		}
		if closeErr != nil {
			return 0, 0, fmt.Errorf("close local blob %q: %w", key, closeErr)
		}
		if written != objInfo.Size {
			return 0, 0, fmt.Errorf("blob %q upload size mismatch: uploaded=%d local=%d", key, written, objInfo.Size)
		}

		verifyRC, s3Info, err := s3Backend.Open(ctx, key)
		if err != nil {
			return 0, 0, fmt.Errorf("readback s3 blob %q: %w", key, err)
		}
		s3SHA, s3ReadBytes, verifyErr := hashStreamAndRewind(verifyRC)
		_ = verifyRC.Close()
		if verifyErr != nil {
			return 0, 0, fmt.Errorf("hash s3 blob %q: %w", key, verifyErr)
		}
		if s3Info.Size != objInfo.Size || s3ReadBytes != objInfo.Size || s3SHA != localSHA {
			return 0, 0, fmt.Errorf("blob %q content parity failed: local=(size=%d sha256=%s) s3=(size=%d read=%d sha256=%s)",
				key, objInfo.Size, localSHA, s3Info.Size, s3ReadBytes, s3SHA)
		}
		totalBytes += objInfo.Size
	}
	return len(keys), totalBytes, nil
}

func hashStreamAndRewind(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", 0, err
	}
	if s, ok := r.(io.Seeker); ok {
		if _, serr := s.Seek(0, io.SeekStart); serr != nil {
			return "", 0, serr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func listLocalBlobKeys(rootDir string) ([]string, error) {
	var keys []string
	err := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		rel, err := filepath.Rel(rootDir, path)
		if err != nil {
			return err
		}
		keys = append(keys, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	return keys, nil
}
