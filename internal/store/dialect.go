package store

import (
	"database/sql/driver"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Dialect identifies the SQL backend targeted by Store queries.
type Dialect string

const (
	DialectSQLite   Dialect = "sqlite"
	DialectPostgres Dialect = "postgres"
)

// DetectDialect infers the SQL dialect from a database connection URL or path.
func DetectDialect(dbURL string) Dialect {
	lower := strings.ToLower(strings.TrimSpace(dbURL))
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		return DialectPostgres
	}
	return DialectSQLite
}

// Dialect returns the SQL dialect used by this Store (defaulting to DialectSQLite).
func (s *Store) Dialect() Dialect {
	if s != nil && s.dialect != "" {
		return s.dialect
	}
	return DialectSQLite
}

func (s *Store) rebind(query string) string {
	return Rebind(s.Dialect(), query)
}

func (s *Store) boolParam(v bool) any {
	return SQLBoolParam(s.Dialect(), v)
}

// Rebind converts unquoted, uncommented '?' placeholders to PostgreSQL '$1', '$2', ...
// placeholders when d is DialectPostgres, leaving other dialects unchanged.
func Rebind(d Dialect, query string) string {
	if d != DialectPostgres || !strings.ContainsRune(query, '?') {
		return query
	}

	var b strings.Builder
	b.Grow(len(query) + 16)

	paramIdx := 0
	n := len(query)
	for i := 0; i < n; i++ {
		ch := query[i]
		switch ch {
		case '\'', '"':
			quote := ch
			b.WriteByte(quote)
			i++
			for i < n {
				c := query[i]
				b.WriteByte(c)
				if c == quote {
					if i+1 < n && query[i+1] == quote {
						b.WriteByte(quote)
						i += 2
						continue
					}
					break
				}
				i++
			}
		case '-':
			if i+1 < n && query[i+1] == '-' {
				b.WriteString("--")
				i += 2
				for i < n {
					c := query[i]
					b.WriteByte(c)
					if c == '\n' {
						break
					}
					i++
				}
				continue
			}
			b.WriteByte(ch)
		case '/':
			if i+1 < n && query[i+1] == '*' {
				b.WriteString("/*")
				i += 2
				depth := 1
				for i < n && depth > 0 {
					if query[i] == '/' && i+1 < n && query[i+1] == '*' {
						b.WriteString("/*")
						depth++
						i += 2
						continue
					}
					if query[i] == '*' && i+1 < n && query[i+1] == '/' {
						b.WriteString("*/")
						depth--
						if depth == 0 {
							i++
							break
						}
						i += 2
						continue
					}
					b.WriteByte(query[i])
					i++
				}
				continue
			}
			b.WriteByte(ch)
		case '?':
			paramIdx++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(paramIdx))
		default:
			b.WriteByte(ch)
		}
	}
	return b.String()
}

// SQLBool scans SQLite integer/text booleans and PostgreSQL native booleans uniformly.
type SQLBool bool

// Scan implements sql.Scanner across nil, bool, numeric, byte slice, and string values.
func (b *SQLBool) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*b = false
		return nil
	case bool:
		*b = SQLBool(v)
		return nil
	case int64:
		*b = v != 0
		return nil
	case float64:
		*b = v != 0
		return nil
	case []byte:
		parsed, err := parseSQLBoolString(string(v))
		if err != nil {
			return err
		}
		*b = SQLBool(parsed)
		return nil
	case string:
		parsed, err := parseSQLBoolString(v)
		if err != nil {
			return err
		}
		*b = SQLBool(parsed)
		return nil
	default:
		return fmt.Errorf("store.SQLBool: unsupported scan type %T", src)
	}
}

func parseSQLBoolString(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "t":
		return true, nil
	case "0", "false", "f":
		return false, nil
	default:
		return false, fmt.Errorf("store.SQLBool: invalid boolean value %q", s)
	}
}

// Value implements driver.Valuer.
func (b SQLBool) Value() (driver.Value, error) {
	return bool(b), nil
}

// SQLBoolParam returns a dialect-appropriate boolean query parameter (bool for PostgreSQL, 1/0 for SQLite).
func SQLBoolParam(d Dialect, v bool) any {
	if d == DialectPostgres {
		return v
	}
	if v {
		return 1
	}
	return 0
}

// SQLTime scans SQLite TEXT timestamps and PostgreSQL native time.Time values into UTC time.Time.
type SQLTime time.Time

// Scan implements sql.Scanner across nil, time.Time, string, and []byte.
func (t *SQLTime) Scan(src any) error {
	parsed, _, err := scanTimeValue(src)
	if err != nil {
		return fmt.Errorf("store.SQLTime: %w", err)
	}
	*t = SQLTime(parsed)
	return nil
}

// Time returns the underlying time.Time value.
func (t SQLTime) Time() time.Time {
	return time.Time(t)
}

// SQLNullTime scans nullable SQLite TEXT timestamps and PostgreSQL TIMESTAMPTZ values.
type SQLNullTime struct {
	Valid bool
	Time  time.Time
}

// Scan implements sql.Scanner across nil, time.Time, string, and []byte.
func (nt *SQLNullTime) Scan(src any) error {
	parsed, valid, err := scanTimeValue(src)
	if err != nil {
		nt.Valid = false
		nt.Time = time.Time{}
		return fmt.Errorf("store.SQLNullTime: %w", err)
	}
	nt.Valid = valid
	nt.Time = parsed
	return nil
}

// Ptr returns a copy of Time when Valid is true, or nil otherwise.
func (nt SQLNullTime) Ptr() *time.Time {
	if !nt.Valid {
		return nil
	}
	t := nt.Time
	return &t
}

func scanTimeValue(src any) (time.Time, bool, error) {
	switch v := src.(type) {
	case nil:
		return time.Time{}, false, nil
	case time.Time:
		return v.UTC(), true, nil
	case []byte:
		s := strings.TrimSpace(string(v))
		if s == "" {
			return time.Time{}, false, nil
		}
		t, err := parseTime(s)
		if err != nil {
			return time.Time{}, false, err
		}
		return t, true, nil
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return time.Time{}, false, nil
		}
		t, err := parseTime(s)
		if err != nil {
			return time.Time{}, false, err
		}
		return t, true, nil
	default:
		return time.Time{}, false, fmt.Errorf("unsupported scan type %T", src)
	}
}
