package store

import (
	"regexp"
	"strings"
	"testing"
)

// TestPostgresPartitioningReadiness verifies that every high-volume tenant table in the
// PostgreSQL schema carries a NOT NULL workspace_id column and has at least one PRIMARY KEY,
// UNIQUE constraint, or CREATE INDEX whose leading column is workspace_id so declarative
// PARTITION BY HASH (workspace_id) can be adopted without table rewrites (ADR-034 Phase 4).
func TestPostgresPartitioningReadiness(t *testing.T) {
	migs, err := loadEmbeddedMigrations(".pg.sql")
	if err != nil {
		t.Fatalf("loadEmbeddedMigrations(.pg.sql): %v", err)
	}
	var ddl strings.Builder
	for _, m := range migs {
		ddl.WriteString(m.content)
		ddl.WriteByte('\n')
	}
	schema := strings.ToLower(ddl.String())

	highVolumeTables := []string{
		"page",
		"block",
		"block_revision",
		"thread",
		"comment",
		"file",
		"audit_event",
		"page_watch",
		"notification",
	}

	tableRe := regexp.MustCompile(`(?is)create\s+table\s+(?:if\s+not\s+exists\s+)?([a-z0-9_]+)\s*\((.*?)\n\)\s*;`)
	tables := make(map[string]string)
	for _, m := range tableRe.FindAllStringSubmatch(schema, -1) {
		tables[m[1]] = m[2]
	}

	indexRe := regexp.MustCompile(`(?im)create\s+(?:unique\s+)?index\s+(?:if\s+not\s+exists\s+)?[a-z0-9_]+\s+on\s+([a-z0-9_]+)\s*\(\s*([^)]+?)\s*\)`)
	leadingWSIndex := make(map[string]bool)
	for _, m := range indexRe.FindAllStringSubmatch(schema, -1) {
		tbl := m[1]
		cols := strings.Split(m[2], ",")
		if len(cols) > 0 && strings.TrimSpace(strings.Fields(cols[0])[0]) == "workspace_id" {
			leadingWSIndex[tbl] = true
		}
	}

	inlineLeadingWS := regexp.MustCompile(`(?m)^\s*(?:primary\s+key|unique)\s*\(\s*workspace_id\b`)
	wsColRe := regexp.MustCompile(`(?m)^\s*workspace_id\s+uuid\s+not\s+null\b`)

	for _, tbl := range highVolumeTables {
		body, ok := tables[tbl]
		if !ok {
			t.Errorf("high-volume table %q not found in embedded .pg.sql migrations", tbl)
			continue
		}
		if !wsColRe.MatchString(body) {
			t.Errorf("table %q missing `workspace_id uuid not null` column", tbl)
		}
		if !leadingWSIndex[tbl] && !inlineLeadingWS.MatchString(body) {
			t.Errorf("table %q has no index, PRIMARY KEY, or UNIQUE constraint with leading workspace_id", tbl)
		}
	}
}
