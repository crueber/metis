package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTruncateIPAndAuditCheckpointLifecycle(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"not-an-ip", ""},
		{"198.51.100.42", "198.51.100.0/24"},
		{"198.51.100.42/32", "198.51.100.0/24"},
		{"::ffff:198.51.100.99", "198.51.100.0/24"},
		{"2001:db8:abcd:1234::5678", "2001:db8:abcd::/48"},
		{"2001:db8:abcd:1234::/64", "2001:db8:abcd::/48"},
	}
	for _, tc := range cases {
		if got := TruncateIP(tc.in); got != tc.want {
			t.Errorf("TruncateIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u, ws, err := st.EnsureStandaloneOwner(ctx, "audit-owner@local.metis", "", "Audit Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	oldPrune := now.Add(-410 * 24 * time.Hour)
	oldPseudo := now.Add(-120 * 24 * time.Hour)
	recent := now.Add(-10 * 24 * time.Hour)

	e1, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: ws.ID,
		ActorID:     u.ID,
		Action:      "login_success",
		TargetType:  "user",
		TargetID:    u.ID,
		IP:          "198.51.100.88",
		UserAgent:   "Mozilla/5.0 Secret",
		Metadata:    `{"email":"alice@example.com","role":"owner"}`,
		CreatedAt:   oldPrune,
	})
	if err != nil {
		t.Fatalf("AppendAuditEvent e1: %v", err)
	}
	if e1.IP != "198.51.100.0/24" {
		t.Fatalf("expected truncated IPv4 /24, got %q", e1.IP)
	}

	e2, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: ws.ID,
		ActorID:     u.ID,
		Action:      "invite_create",
		TargetType:  "invite",
		TargetID:    "invite-target-1",
		IP:          "2001:db8:abcd:9999::1",
		UserAgent:   "Safari/18.0",
		Metadata:    `{"email":"bob@example.com","role":"member"}`,
		CreatedAt:   oldPseudo,
	})
	if err != nil {
		t.Fatalf("AppendAuditEvent e2: %v", err)
	}
	if e2.IP != "2001:db8:abcd::/48" {
		t.Fatalf("expected truncated IPv6 /48, got %q", e2.IP)
	}

	e3, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: ws.ID,
		ActorID:     u.ID,
		Action:      "page_create",
		TargetType:  "page",
		TargetID:    "page-123",
		IP:          "10.0.1.77",
		UserAgent:   "MetisDesktop",
		Metadata:    `{"title":"Recent"}`,
		CreatedAt:   recent,
	})
	if err != nil {
		t.Fatalf("AppendAuditEvent e3: %v", err)
	}

	// Permanent append-only triggers must block unauthorized UPDATE and DELETE.
	if _, err := st.Writer().ExecContext(ctx, `UPDATE audit_event SET action = 'tampered' WHERE id = ?;`, e3.ID); err == nil {
		t.Fatalf("expected append-only UPDATE trigger to reject action tampering")
	}
	if _, err := st.Writer().ExecContext(ctx, `DELETE FROM audit_event WHERE id = ?;`, e3.ID); err == nil {
		t.Fatalf("expected append-only DELETE trigger to reject uncheckpointed deletion")
	}

	ok, err := st.VerifyAuditChain(ctx)
	if err != nil || !ok {
		t.Fatalf("VerifyAuditChain before retention: ok=%v err=%v", ok, err)
	}

	ret, err := st.PruneAndPseudonymizeAuditEvents(ctx, now.Add(-90*24*time.Hour), now.Add(-400*24*time.Hour))
	if err != nil {
		t.Fatalf("PruneAndPseudonymizeAuditEvents: %v", err)
	}
	if ret.Pruned != 1 || ret.Pseudonymized != 1 {
		t.Fatalf("expected pruned=1 pseudo=1, got pruned=%d pseudo=%d", ret.Pruned, ret.Pseudonymized)
	}

	// Verify chain remains valid and kept rows preserved their original hash!
	ok, err = st.VerifyAuditChain(ctx)
	if err != nil || !ok {
		t.Fatalf("VerifyAuditChain after retention: ok=%v err=%v", ok, err)
	}

	evts, err := st.ListAuditEvents(ctx, ws.ID, 10, 0)
	if err != nil || len(evts) != 2 {
		t.Fatalf("ListAuditEvents after retention: len=%d err=%v", len(evts), err)
	}
	// Find e2 (pseudonymized) and e3 (untouched)
	var gotE2, gotE3 AuditEvent
	for _, ev := range evts {
		if ev.ID == e2.ID {
			gotE2 = ev
		} else if ev.ID == e3.ID {
			gotE3 = ev
		}
	}
	if gotE2.Hash != e2.Hash || gotE3.Hash != e3.Hash {
		t.Fatalf("expected hashes untouched after checkpoint prune/pseudonymize")
	}
	if gotE2.ActorID != "" || gotE2.IP != "" || gotE2.UserAgent != "" || gotE2.TargetID != "redacted" || strings.Contains(gotE2.Metadata, "bob@example.com") {
		t.Fatalf("expected e2 PII scrubbed, got %+v", gotE2)
	}

	// Appending a new event after checkpoint must keep the chain valid.
	if _, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: ws.ID,
		ActorID:     u.ID,
		Action:      "post_prune",
		TargetType:  "page",
		TargetID:    "page-456",
		CreatedAt:   now,
	}); err != nil {
		t.Fatalf("AppendAuditEvent post-prune: %v", err)
	}
	if ok, err := st.VerifyAuditChain(ctx); err != nil || !ok {
		t.Fatalf("VerifyAuditChain post-append: ok=%v err=%v", ok, err)
	}

	// Running retention when all rows are pruned should chain the next event to audit_checkpoint.
	retAll, err := st.PruneAndPseudonymizeAuditEvents(ctx, now.Add(time.Hour), now.Add(time.Hour))
	if err != nil || retAll.Pruned != 3 {
		t.Fatalf("prune all: pruned=%d err=%v", retAll.Pruned, err)
	}
	eAfterEmpty, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: ws.ID,
		ActorID:     u.ID,
		Action:      "after_empty",
		TargetType:  "workspace",
		TargetID:    ws.ID,
		CreatedAt:   now.Add(2 * time.Hour),
	})
	if err != nil || eAfterEmpty.PrevHash == "" {
		t.Fatalf("expected post-empty event to anchor to checkpoint prev_hash, got %+v err=%v", eAfterEmpty, err)
	}
	if ok, err := st.VerifyAuditChain(ctx); err != nil || !ok {
		t.Fatalf("VerifyAuditChain after empty-prune append: ok=%v err=%v", ok, err)
	}
}

func TestListPageAncestorsMovePageAndEncryptedBackup(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u, ws, err := st.EnsureStandaloneOwner(ctx, "anc-owner@local.metis", "", "Anc Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}

	viewRole := "view"
	root, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Restricted Root",
		CreatedBy:   u.ID,
		Restricted:  true,
		GeneralRole: &viewRole,
	})
	if err != nil {
		t.Fatalf("CreatePage root: %v", err)
	}
	child, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &root.ID,
		Title:        "Child Page",
		CreatedBy:    u.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage child: %v", err)
	}
	anc, err := st.ListPageAncestors(ctx, ws.ID, child.ID)
	if err != nil || len(anc) != 2 || anc[0].ID != child.ID || anc[1].ID != root.ID {
		t.Fatalf("ListPageAncestors: got %+v err=%v", anc, err)
	}

	// Move child out of restricted root -> must atomically inherit Restricted=true + GeneralRole="view".
	moved, err := st.MovePage(ctx, ws.ID, child.ID, nil, nil, nil, u.ID, time.Now().UTC())
	if err != nil {
		t.Fatalf("MovePage: %v", err)
	}
	if !moved.Restricted || moved.GeneralRole == nil || *moved.GeneralRole != "view" {
		t.Fatalf("expected moved page to inherit restriction from ancestor, got restricted=%v general_role=%v", moved.Restricted, moved.GeneralRole)
	}

	// Test Backup + EncryptBackupFile + WriteBackupManifestFiles + DecryptBackupFile + Restore.
	backupDir := filepath.Join(tmpDir, "backups")
	manifest, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	plainDB := filepath.Join(backupDir, manifest.DBFile)
	encPath, cipherName, encSum, err := EncryptBackupFile(ctx, plainDB, "super-secret-backup-key-32bytes!", "")
	if err != nil || encSum == "" || cipherName == "" {
		t.Fatalf("EncryptBackupFile: path=%q sum=%q cipher=%q err=%v", encPath, encSum, cipherName, err)
	}
	manifest.Encrypted = true
	manifest.Cipher = cipherName
	manifest.EncryptedFile = filepath.Base(encPath)
	manifest.EncryptedSHA256 = encSum
	snapPath := SnapshotManifestPath(plainDB)
	if err := WriteBackupManifestFiles(backupDir, snapPath, manifest); err != nil {
		t.Fatalf("WriteBackupManifestFiles: %v", err)
	}

	// Verify manifest JSON round-trip.
	raw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read snap manifest: %v", err)
	}
	var decoded BackupManifest
	if err := json.Unmarshal(raw, &decoded); err != nil || !decoded.Encrypted || decoded.Cipher != cipherName {
		t.Fatalf("decoded manifest mismatch: %+v err=%v", decoded, err)
	}

	// Wrong key must fail closed.
	decOut := filepath.Join(tmpDir, "decrypted.db")
	if err := DecryptBackupFile(ctx, encPath, decOut, "wrong-key", ""); err == nil {
		t.Fatalf("expected wrong decryption key to fail")
	}
	// Right key succeeds.
	if err := DecryptBackupFile(ctx, encPath, decOut, "super-secret-backup-key-32bytes!", ""); err != nil {
		t.Fatalf("DecryptBackupFile: %v", err)
	}
	// Verify ErrAuditChainTampered sentinel exists and is non-nil.
	if errors.Is(ErrAuditChainTampered, nil) {
		t.Fatalf("ErrAuditChainTampered must be non-nil")
	}
}
