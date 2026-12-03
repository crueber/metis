package store

import (
	"regexp"
	"strings"
	"testing"
)

// TestPostgresPartitioningReadiness verifies:
//  1. Every high-volume tenant table in the PostgreSQL schema carries `workspace_id uuid not null`.
//  2. After applying all CREATE INDEX / DROP INDEX statements across .pg.sql migrations, every
//     high-volume table has at least one active index, PRIMARY KEY, or UNIQUE constraint whose
//     leading column is `workspace_id` (for tenant-scoped query locality), and unused 0008/0009
//     indexes replaced by Migration 0010 are no longer active.
//  3. Honestly reports PostgreSQL declarative `PARTITION BY HASH (workspace_id)` PK/UNIQUE
//     readiness: PostgreSQL requires every PRIMARY KEY and UNIQUE constraint on a partitioned
//     table to include the partition key (`workspace_id`). Only `page_watch` satisfies that
//     without a table/PK rewrite today; the remaining tables keep single-column `id` PKs (and
//     global unique keys on `block_revision`, `comment`, `audit_event`) until Phase 4 PK rebuilds.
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

	type idxMeta struct {
		table     string
		leadingWS bool
	}
	activeIndexes := make(map[string]idxMeta)
	createIdxRe := regexp.MustCompile(`(?im)create\s+(?:unique\s+)?index\s+(?:if\s+not\s+exists\s+)?([a-z0-9_]+)\s+on\s+([a-z0-9_]+)\s*(?:using\s+[a-z0-9_]+\s*)?\(\s*([^)]+?)\s*\)`)
	dropIdxRe := regexp.MustCompile(`(?im)drop\s+index\s+(?:if\s+exists\s+)?([a-z0-9_]+)\s*;`)

	for _, m := range migs {
		lower := strings.ToLower(m.content)
		for _, match := range dropIdxRe.FindAllStringSubmatch(lower, -1) {
			delete(activeIndexes, match[1])
		}
		for _, match := range createIdxRe.FindAllStringSubmatch(lower, -1) {
			idxName := match[1]
			tbl := match[2]
			cols := strings.Split(match[3], ",")
			lead := len(cols) > 0 && strings.TrimSpace(strings.Fields(cols[0])[0]) == "workspace_id"
			activeIndexes[idxName] = idxMeta{table: tbl, leadingWS: lead}
		}
	}

	for _, stale := range []string{"block_revision_ws_block_idx", "block_revision_ws_page_idx", "idx_page_watch_user"} {
		if _, exists := activeIndexes[stale]; exists {
			t.Errorf("expected unused index %q to be dropped by migration 0010", stale)
		}
	}
	for _, required := range []string{"block_revision_created_at_idx", "block_revision_ws_page_ver_idx"} {
		if _, exists := activeIndexes[required]; !exists {
			t.Errorf("expected query-aligned index %q to be active after migration 0010", required)
		}
	}

	leadingWSIndex := make(map[string]bool)
	for _, idx := range activeIndexes {
		if idx.leadingWS {
			leadingWSIndex[idx.table] = true
		}
	}

	inlineLeadingWS := regexp.MustCompile(`(?m)^\s*(?:primary\s+key|unique)\s*\(\s*workspace_id\b`)
	wsColRe := regexp.MustCompile(`(?m)^\s*workspace_id\s+uuid\s+not\s+null\b`)
	inlineColPKOrUQRe := regexp.MustCompile(`(?m)^\s*[a-z0-9_]+\s+[^,\n]*\b(?:primary\s+key|unique)\b`)
	tablePKOrUQRe := regexp.MustCompile(`(?m)^\s*(?:primary\s+key|unique)\s*\(\s*([^)]+)\s*\)`)

	// Check which tables already include workspace_id in EVERY PK/UNIQUE constraint (zero-rewrite hash partitioning).
	partitionKeySafe := make(map[string]bool)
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
			t.Errorf("table %q has no active index, PRIMARY KEY, or UNIQUE constraint with leading workspace_id", tbl)
		}

		allKeysHaveWS := true
		if inlineColPKOrUQRe.MatchString(body) {
			allKeysHaveWS = false
		}
		for _, km := range tablePKOrUQRe.FindAllStringSubmatch(body, -1) {
			if !strings.Contains(km[1], "workspace_id") {
				allKeysHaveWS = false
			}
		}
		partitionKeySafe[tbl] = allKeysHaveWS
	}

	// page_watch already embeds workspace_id in its composite PRIMARY KEY (workspace_id, page_id, user_id).
	if !partitionKeySafe["page_watch"] {
		t.Errorf("expected page_watch to satisfy PostgreSQL PARTITION BY HASH (workspace_id) PK requirements")
	}

	// Tables with single-column id PKs or global UNIQUE keys still require PK/UNIQUE rebuilds before declarative partitioning.
	expectedRewriteNeeded := []string{"page", "block", "block_revision", "thread", "comment", "file", "audit_event", "notification"}
	for _, tbl := range expectedRewriteNeeded {
		if partitionKeySafe[tbl] {
			t.Errorf("table %q now embeds workspace_id in all PK/UNIQUE constraints; update expectedRewriteNeeded list", tbl)
		}
	}
}
