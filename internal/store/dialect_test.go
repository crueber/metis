package store

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestDialectDetect(t *testing.T) {
	tests := []struct {
		name  string
		dbURL string
		want  Dialect
	}{
		{name: "empty", dbURL: "", want: DialectSQLite},
		{name: "sqlite path", dbURL: "/var/lib/metis/metis.db", want: DialectSQLite},
		{name: "sqlite file url", dbURL: "file:/tmp/metis.db?_pragma=busy_timeout(5000)", want: DialectSQLite},
		{name: "postgres lowercase", dbURL: "postgres://user:pass@localhost:5432/metis?sslmode=disable", want: DialectPostgres},
		{name: "postgresql lowercase", dbURL: "postgresql://user:pass@db.internal:5432/metis", want: DialectPostgres},
		{name: "postgres uppercase with whitespace", dbURL: "  POSTGRESQL://db.internal/metis  ", want: DialectPostgres},
		{name: "postgres scheme prefix uppercase", dbURL: "\tPostgres://localhost/metis", want: DialectPostgres},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectDialect(tc.dbURL); got != tc.want {
				t.Fatalf("DetectDialect(%q) = %q, want %q", tc.dbURL, got, tc.want)
			}
		})
	}
}

func TestRebind(t *testing.T) {
	tests := []struct {
		name    string
		dialect Dialect
		query   string
		want    string
	}{
		{
			name:    "sqlite unchanged",
			dialect: DialectSQLite,
			query:   "SELECT * FROM page WHERE workspace_id = ? AND slug = ?",
			want:    "SELECT * FROM page WHERE workspace_id = ? AND slug = ?",
		},
		{
			name:    "empty dialect unchanged",
			dialect: Dialect(""),
			query:   "SELECT * FROM page WHERE id = ?",
			want:    "SELECT * FROM page WHERE id = ?",
		},
		{
			name:    "postgres without placeholders",
			dialect: DialectPostgres,
			query:   "SELECT 1",
			want:    "SELECT 1",
		},
		{
			name:    "postgres multi placeholder",
			dialect: DialectPostgres,
			query:   "INSERT INTO t (a, b, c) VALUES (?, ?, ?) ON CONFLICT (a) DO UPDATE SET b = ?, c = ?",
			want:    "INSERT INTO t (a, b, c) VALUES ($1, $2, $3) ON CONFLICT (a) DO UPDATE SET b = $4, c = $5",
		},
		{
			name:    "single quoted string with escaped quotes and question marks",
			dialect: DialectPostgres,
			query:   "SELECT 'what''s ? up?' AS msg, id FROM page WHERE workspace_id = ? AND title <> '?' AND slug = ?",
			want:    "SELECT 'what''s ? up?' AS msg, id FROM page WHERE workspace_id = $1 AND title <> '?' AND slug = $2",
		},
		{
			name:    "double quoted identifiers with escaped quotes and question marks",
			dialect: DialectPostgres,
			query:   `SELECT "col?name", "a""?b" FROM "tbl?" WHERE id = ? AND owner_id = ?`,
			want:    `SELECT "col?name", "a""?b" FROM "tbl?" WHERE id = $1 AND owner_id = $2`,
		},
		{
			name:    "line comments preserve question marks",
			dialect: DialectPostgres,
			query:   "-- filter by ?\nSELECT id FROM page WHERE workspace_id = ? -- trailing ?\nAND deleted_at IS NULL AND id = ?",
			want:    "-- filter by ?\nSELECT id FROM page WHERE workspace_id = $1 -- trailing ?\nAND deleted_at IS NULL AND id = $2",
		},
		{
			name:    "line comment at eof without newline",
			dialect: DialectPostgres,
			query:   "SELECT id FROM page WHERE id = ? -- why ?",
			want:    "SELECT id FROM page WHERE id = $1 -- why ?",
		},
		{
			name:    "block comments and nested block comments preserve question marks",
			dialect: DialectPostgres,
			query:   "/* skip ? */ SELECT /* /* nested ? */ still ? */ id FROM page WHERE a = ? AND b = ?",
			want:    "/* skip ? */ SELECT /* /* nested ? */ still ? */ id FROM page WHERE a = $1 AND b = $2",
		},
		{
			name:    "arithmetic minus and division do not trigger comment mode",
			dialect: DialectPostgres,
			query:   "SELECT a - b, c / d FROM t WHERE x = ? AND y = ?",
			want:    "SELECT a - b, c / d FROM t WHERE x = $1 AND y = $2",
		},
		{
			name:    "unterminated string or comment does not panic",
			dialect: DialectPostgres,
			query:   "SELECT ? FROM t WHERE note = 'unterminated ?",
			want:    "SELECT $1 FROM t WHERE note = 'unterminated ?",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Rebind(tc.dialect, tc.query); got != tc.want {
				t.Fatalf("Rebind(%q, %q)\n got: %q\nwant: %q", tc.dialect, tc.query, got, tc.want)
			}
		})
	}

	var nilStore *Store
	if got := nilStore.Dialect(); got != DialectSQLite {
		t.Fatalf("(*Store)(nil).Dialect() = %q, want %q", got, DialectSQLite)
	}
	if got := nilStore.rebind("SELECT ?"); got != "SELECT ?" {
		t.Fatalf("(*Store)(nil).rebind() = %q, want %q", got, "SELECT ?")
	}
}

func TestSQLBool(t *testing.T) {
	validCases := []struct {
		name string
		src  any
		want bool
	}{
		{name: "nil", src: nil, want: false},
		{name: "bool true", src: true, want: true},
		{name: "bool false", src: false, want: false},
		{name: "int64 one", src: int64(1), want: true},
		{name: "int64 nonzero", src: int64(-5), want: true},
		{name: "int64 zero", src: int64(0), want: false},
		{name: "float64 nonzero", src: float64(1.0), want: true},
		{name: "float64 zero", src: float64(0), want: false},
		{name: "string 1", src: "1", want: true},
		{name: "string true", src: "true", want: true},
		{name: "string t", src: "t", want: true},
		{name: "string TRUE trimmed", src: " TRUE ", want: true},
		{name: "string 0", src: "0", want: false},
		{name: "string false", src: "false", want: false},
		{name: "string f", src: "f", want: false},
		{name: "bytes t", src: []byte("t"), want: true},
		{name: "bytes false", src: []byte("false"), want: false},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			var b SQLBool
			if err := b.Scan(tc.src); err != nil {
				t.Fatalf("Scan(%#v) unexpected error: %v", tc.src, err)
			}
			if bool(b) != tc.want {
				t.Fatalf("Scan(%#v) = %v, want %v", tc.src, bool(b), tc.want)
			}
			v, err := b.Value()
			if err != nil {
				t.Fatalf("Value() unexpected error: %v", err)
			}
			if bv, ok := v.(bool); !ok || bv != tc.want {
				t.Fatalf("Value() = %#v, want %v", v, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name string
		src  any
	}{
		{name: "invalid string", src: "maybe"},
		{name: "empty string", src: ""},
		{name: "invalid bytes", src: []byte("yesno")},
		{name: "unsupported type", src: time.Now()},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			var b SQLBool
			if err := b.Scan(tc.src); err == nil {
				t.Fatalf("Scan(%#v) expected error, got nil", tc.src)
			}
		})
	}

	if got := SQLBoolParam(DialectPostgres, true); got != true {
		t.Fatalf("SQLBoolParam(postgres, true) = %#v, want true", got)
	}
	if got := SQLBoolParam(DialectPostgres, false); got != false {
		t.Fatalf("SQLBoolParam(postgres, false) = %#v, want false", got)
	}
	if got := SQLBoolParam(DialectSQLite, true); got != 1 {
		t.Fatalf("SQLBoolParam(sqlite, true) = %#v, want 1", got)
	}
	if got := SQLBoolParam(DialectSQLite, false); got != 0 {
		t.Fatalf("SQLBoolParam(sqlite, false) = %#v, want 0", got)
	}
}

func TestSQLTimeAndSQLNullTime(t *testing.T) {
	loc := time.FixedZone("CST", -6*3600)
	sample := time.Date(2026, 12, 3, 8, 30, 15, 123000000, loc)
	wantUTC := sample.UTC()

	t.Run("SQLTime valid sources", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  any
			want time.Time
		}{
			{name: "time.Time converts to UTC", src: sample, want: wantUTC},
			{name: "string timeLayout", src: formatTime(wantUTC), want: wantUTC},
			{name: "bytes RFC3339", src: []byte("2026-12-03T14:30:15Z"), want: time.Date(2026, 12, 3, 14, 30, 15, 0, time.UTC)},
			{name: "sqlite datetime", src: "2026-12-03 14:30:15", want: time.Date(2026, 12, 3, 14, 30, 15, 0, time.UTC)},
			{name: "nil sets zero", src: nil, want: time.Time{}},
			{name: "empty string sets zero", src: "  ", want: time.Time{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var st SQLTime
				if err := st.Scan(tc.src); err != nil {
					t.Fatalf("SQLTime.Scan(%#v) error: %v", tc.src, err)
				}
				if !st.Time().Equal(tc.want) {
					t.Fatalf("SQLTime.Scan(%#v) = %v, want %v", tc.src, st.Time(), tc.want)
				}
			})
		}
	})

	t.Run("SQLTime errors", func(t *testing.T) {
		for _, src := range []any{"not-a-timestamp", []byte("bad"), 12345} {
			var st SQLTime
			if err := st.Scan(src); err == nil {
				t.Fatalf("SQLTime.Scan(%#v) expected error, got nil", src)
			}
		}
	})

	t.Run("SQLNullTime", func(t *testing.T) {
		var nt SQLNullTime
		if err := nt.Scan(nil); err != nil {
			t.Fatalf("Scan(nil) error: %v", err)
		}
		if nt.Valid || !nt.Time.IsZero() || nt.Ptr() != nil {
			t.Fatalf("expected invalid zero SQLNullTime for nil, got %+v", nt)
		}

		if err := nt.Scan(""); err != nil {
			t.Fatalf("Scan(\"\") error: %v", err)
		}
		if nt.Valid || nt.Ptr() != nil {
			t.Fatalf("expected invalid SQLNullTime for empty string, got %+v", nt)
		}

		if err := nt.Scan(sample); err != nil {
			t.Fatalf("Scan(time.Time) error: %v", err)
		}
		if !nt.Valid || !nt.Time.Equal(wantUTC) || nt.Ptr() == nil || !nt.Ptr().Equal(wantUTC) {
			t.Fatalf("unexpected SQLNullTime after time.Time scan: %+v", nt)
		}

		if err := nt.Scan([]byte(formatTime(wantUTC))); err != nil {
			t.Fatalf("Scan([]byte) error: %v", err)
		}
		if !nt.Valid || !nt.Time.Equal(wantUTC) {
			t.Fatalf("unexpected SQLNullTime after []byte scan: %+v", nt)
		}

		if err := nt.Scan("invalid-date"); err == nil {
			t.Fatal("expected error for invalid date string")
		} else if nt.Valid {
			t.Fatal("expected Valid=false after scan error")
		}

		if err := nt.Scan(42); err == nil {
			t.Fatal("expected error for unsupported scan type")
		} else if nt.Valid {
			t.Fatal("expected Valid=false after unsupported type error")
		}
	})
}

func TestDialectConstraintErrors(t *testing.T) {
	if isUniqueViolation(nil) {
		t.Fatal("isUniqueViolation(nil) = true, want false")
	}
	if isForeignKeyViolation(nil) {
		t.Fatal("isForeignKeyViolation(nil) = true, want false")
	}

	uniqueErrs := []error{
		errors.New("constraint failed: UNIQUE constraint failed: workspace.slug"),
		errors.New("SQLITE_CONSTRAINT_UNIQUE"),
		errors.New("ERROR: duplicate key value violates unique constraint \"workspace_slug_key\" (SQLSTATE 23505)"),
		errors.New("pq: duplicate key value violates unique constraint \"app_user_email_key\""),
		errors.New("SQLSTATE 23505"),
	}
	for _, err := range uniqueErrs {
		if !isUniqueViolation(err) {
			t.Errorf("isUniqueViolation(%q) = false, want true", err.Error())
		}
		if isForeignKeyViolation(err) {
			t.Errorf("isForeignKeyViolation(%q) = true, want false", err.Error())
		}
	}

	fkErrs := []error{
		errors.New("constraint failed: FOREIGN KEY constraint failed"),
		errors.New("SQLITE_CONSTRAINT_FOREIGNKEY"),
		errors.New("ERROR: insert or update on table \"page\" violates foreign key constraint \"page_workspace_id_fkey\" (SQLSTATE 23503)"),
		errors.New("SQLSTATE 23503"),
	}
	for _, err := range fkErrs {
		if !isForeignKeyViolation(err) {
			t.Errorf("isForeignKeyViolation(%q) = false, want true", err.Error())
		}
		if isUniqueViolation(err) {
			t.Errorf("isUniqueViolation(%q) = true, want false", err.Error())
		}
	}

	otherErr := errors.New("connection reset by peer")
	if isUniqueViolation(otherErr) || isForeignKeyViolation(otherErr) {
		t.Fatal("unrelated error matched constraint violation helper")
	}
}

func TestShareVisitorUserOnConflictDoNothing(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()

	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	// Exercise concurrent EnsureShareVisitorUser calls so INSERT ... ON CONFLICT DO NOTHING is hit.
	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	users := make(chan User, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u, err := st.EnsureShareVisitorUser(ctx)
			if err != nil {
				errs <- err
				return
			}
			users <- u
		}()
	}
	wg.Wait()
	close(errs)
	close(users)

	for err := range errs {
		t.Fatalf("EnsureShareVisitorUser failed: %v", err)
	}
	var firstID string
	for u := range users {
		if firstID == "" {
			firstID = u.ID
		} else if u.ID != firstID {
			t.Fatalf("EnsureShareVisitorUser returned inconsistent IDs: %q vs %q", firstID, u.ID)
		}
	}
}
