package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCreateAndApplyReverseDeltaShiftImmuneVacuum(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	workDir := t.TempDir()

	st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "delta@local.metis", "hash", "Delta Owner")
	if err != nil {
		t.Fatal(err)
	}

	// Seed substantial content so VACUUM INTO produces a multi-hundred-KiB SQLite database
	// with realistic page shifts when pages/blocks are later modified or deleted.
	var pageIDs []string
	for i := 0; i < 60; i++ {
		p, err := st.CreatePage(ctx, CreatePageInput{
			WorkspaceID: ws.ID,
			Title:       fmt.Sprintf("Delta Seed Page %03d", i),
			CreatedBy:   owner.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		pageIDs = append(pageIDs, p.ID)
	}
	now := time.Now().UTC()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		for i, pid := range pageIDs {
			for j := 0; j < 4; j++ {
				body := fmt.Sprintf("Page %d Block %d %s", i, j, strings.Repeat("metis-delta-content-", 12))
				if _, err := st.InsertBlockTx(ctx, tx, Block{
					ID:          fmt.Sprintf("01900000-0000-7000-8000-%06d%06d", i, j),
					WorkspaceID: ws.ID,
					PageID:      pid,
					Depth:       0,
					OrderKey:    fmt.Sprintf("V%02d", j),
					Type:        "paragraph",
					Props:       fmt.Sprintf(`{"text":[{"t":"text","v":%q}]}`, body),
					PlainText:   body,
					Version:     1,
					CreatedBy:   owner.ID,
					UpdatedBy:   owner.ID,
					CreatedAt:   now,
					UpdatedAt:   now,
				}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	s1Path := filepath.Join(workDir, "s1.db")
	if _, err := st.Writer().ExecContext(ctx, "VACUUM INTO ?;", s1Path); err != nil {
		t.Fatalf("VACUUM INTO s1: %v", err)
	}

	// Mutate DB: delete early pages (causing B-tree page shifts on VACUUM INTO) and add new pages.
	for i := 0; i < 5; i++ {
		if err := st.DeletePageSoft(ctx, ws.ID, pageIDs[i], owner.ID, now); err != nil {
			t.Fatalf("DeletePageSoft(%d): %v", i, err)
		}
	}
	for i := 0; i < 3; i++ {
		if _, err := st.CreatePage(ctx, CreatePageInput{
			WorkspaceID: ws.ID,
			Title:       fmt.Sprintf("After Edit Page %d", i),
			CreatedBy:   owner.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}

	s2Path := filepath.Join(workDir, "s2.db")
	if _, err := st.Writer().ExecContext(ctx, "VACUUM INTO ?;", s2Path); err != nil {
		t.Fatalf("VACUUM INTO s2: %v", err)
	}

	s1SHA, s1Size, err := hashFile(s1Path)
	if err != nil {
		t.Fatal(err)
	}
	deltaPath := filepath.Join(workDir, "s1.rdelta.gz")
	deltaSHA, deltaSize, err := CreateReverseDelta(s2Path, s1Path, deltaPath)
	if err != nil {
		t.Fatalf("CreateReverseDelta: %v", err)
	}
	if deltaSHA == "" || deltaSize <= 0 {
		t.Fatalf("invalid delta metadata: sha=%q size=%d", deltaSHA, deltaSize)
	}
	if deltaSize >= s1Size/2 {
		t.Fatalf("expected reverse delta (%d B) to be much smaller than full DB (%d B)", deltaSize, s1Size)
	}
	t.Logf("reverse delta size: full_db=%d B, rdelta_gz=%d B (%.1f%% savings)",
		s1Size, deltaSize, 100.0*float64(s1Size-deltaSize)/float64(s1Size))

	reconstructedPath := filepath.Join(workDir, "s1-restored.db")
	if err := ApplyReverseDelta(s2Path, deltaPath, reconstructedPath); err != nil {
		t.Fatalf("ApplyReverseDelta: %v", err)
	}

	gotSHA, gotSize, err := hashFile(reconstructedPath)
	if err != nil {
		t.Fatal(err)
	}
	if gotSHA != s1SHA || gotSize != s1Size {
		t.Fatalf("reconstructed DB mismatch: got %s (%d), want %s (%d)", gotSHA, gotSize, s1SHA, s1Size)
	}

	// Wrong base DB must fail closed before writing output.
	wrongOut := filepath.Join(workDir, "wrong-base-out.db")
	if err := ApplyReverseDelta(s1Path, deltaPath, wrongOut); err == nil {
		t.Fatal("expected ApplyReverseDelta with wrong base DB to fail closed")
	}
	if _, err := os.Stat(wrongOut); !os.IsNotExist(err) {
		t.Fatalf("expected no output file on failed ApplyReverseDelta, stat err=%v", err)
	}
}

func TestBackupMultiStepReverseDeltaChainAndFailClosedCorruption(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	backupDir := t.TempDir()

	st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	owner, ws, err := st.EnsureStandaloneOwner(ctx, "chain@local.metis", "hash", "Chain Owner")
	if err != nil {
		t.Fatal(err)
	}

	// S1
	p1, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Chain One", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	m1, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}

	// S2 (compacts S1 -> S1.rdelta.gz based on S2.db)
	p2, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Chain Two", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}

	// S3 (compacts S2 -> S2.rdelta.gz based on S3.db)
	p3, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Chain Three", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	m3, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	// Verify only S3.db remains as a full DB; S1 and S2 were compacted to .rdelta.gz.
	if _, err := os.Stat(filepath.Join(backupDir, m3.DBFile)); err != nil {
		t.Fatalf("expected newest full DB %s on disk: %v", m3.DBFile, err)
	}
	for _, oldDB := range []string{m1.DBFile, m2.DBFile} {
		if _, err := os.Stat(filepath.Join(backupDir, oldDB)); !os.IsNotExist(err) {
			t.Fatalf("expected compacted old DB %s removed from disk", oldDB)
		}
	}

	m1Loaded, err := loadAndValidateBackupManifest(filepath.Join(backupDir, m1.DBFile))
	if err != nil {
		t.Fatal(err)
	}
	m2Loaded, err := loadAndValidateBackupManifest(filepath.Join(backupDir, m2.DBFile))
	if err != nil {
		t.Fatal(err)
	}
	if m1Loaded.DeltaFile == "" || m1Loaded.DeltaBaseFile != m2.DBFile {
		t.Fatalf("unexpected m1 delta chain: %+v", m1Loaded)
	}
	if m2Loaded.DeltaFile == "" || m2Loaded.DeltaBaseFile != m3.DBFile {
		t.Fatalf("unexpected m2 delta chain: %+v", m2Loaded)
	}

	// Restore S1 via its original DBFile name AND directly via .rdelta.gz path.
	for _, candidate := range []string{
		filepath.Join(backupDir, m1.DBFile),
		filepath.Join(backupDir, m1Loaded.DeltaFile),
	} {
		restoreDir := t.TempDir()
		if err := Restore(candidate, "", restoreDir); err != nil {
			t.Fatalf("Restore(%s) failed: %v", filepath.Base(candidate), err)
		}
		restored, err := Open(ctx, restoreDir, filepath.Join(restoreDir, "metis.db"), Options{NoLock: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := restored.GetPageByID(ctx, ws.ID, p1.ID); err != nil {
			t.Fatalf("expected p1 in restored S1: %v", err)
		}
		if _, err := restored.GetPageByID(ctx, ws.ID, p2.ID); err == nil {
			t.Fatalf("did not expect p2 in restored S1")
		}
		if _, err := restored.GetPageByID(ctx, ws.ID, p3.ID); err == nil {
			t.Fatalf("did not expect p3 in restored S1")
		}
		doc, err := restored.DoctorVerify(ctx)
		_ = restored.Close()
		if err != nil || !doc.IntegrityOK || !doc.ChecksumsOK || !doc.SchemaOK || !doc.FTS5OK || !doc.AuditChainOK {
			t.Fatalf("DoctorVerify on restored S1 failed: %+v err=%v", doc, err)
		}
	}

	// Fail-closed corruption test: tamper 1 byte of S1.rdelta.gz and verify live targetDataDir is untouched.
	liveDir := t.TempDir()
	liveDB := filepath.Join(liveDir, "metis.db")
	sentinel := []byte("LIVE-SENTINEL-DB")
	if err := os.WriteFile(liveDB, sentinel, 0600); err != nil {
		t.Fatal(err)
	}

	delta1Path := filepath.Join(backupDir, m1Loaded.DeltaFile)
	origDelta1, err := os.ReadFile(delta1Path)
	if err != nil {
		t.Fatal(err)
	}
	tamperedDelta1 := append([]byte(nil), origDelta1...)
	tamperedDelta1[len(tamperedDelta1)/2] ^= 0xff
	if err := os.WriteFile(delta1Path, tamperedDelta1, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Restore(filepath.Join(backupDir, m1.DBFile), "", liveDir); err == nil {
		t.Fatal("expected Restore of tampered reverse delta to fail closed")
	}
	if got, rerr := os.ReadFile(liveDB); rerr != nil || !bytes.Equal(got, sentinel) {
		t.Fatalf("live target DB was clobbered after failed delta restore: got=%q err=%v", string(got), rerr)
	}

	// Restore original S1.rdelta.gz, then delete middle delta S2.rdelta.gz without re-parenting -> must fail closed!
	if err := os.WriteFile(delta1Path, origDelta1, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(backupDir, m2Loaded.DeltaFile)); err != nil {
		t.Fatal(err)
	}
	if err := Restore(filepath.Join(backupDir, m1.DBFile), "", liveDir); err == nil {
		t.Fatal("expected Restore with missing middle delta to fail closed")
	}
	if got, rerr := os.ReadFile(liveDB); rerr != nil || !bytes.Equal(got, sentinel) {
		t.Fatalf("live target DB was clobbered after missing middle delta: got=%q err=%v", string(got), rerr)
	}
}

func TestPruneBackupsReparentsMiddleDeltaNodes(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	backupDir := t.TempDir()

	st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	owner, ws, err := st.EnsureStandaloneOwner(ctx, "prune@local.metis", "hash", "Prune Owner")
	if err != nil {
		t.Fatal(err)
	}

	// Take 4 distinct snapshots and backdate their filenames/manifests so DesktopRetentionPolicy (1/7/0/0):
	// - S1: 2 days ago (kept as oldest day)
	// - S2: 1 day ago at 10:00 (middle node on same day -> pruned!)
	// - S3: 1 day ago at 12:00 (latest on yesterday -> kept!)
	// - S4: today (newest -> kept!)
	p1, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Snap 1 Day-2", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	m1, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}

	p2, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Snap 2 Day-1 Morning", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}

	p3, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Snap 3 Day-1 Noon", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	m3, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}

	p4, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Snap 4 Today", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	m4, err := st.Backup(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	// Rename snapshot bases and rewrite manifests consistently to simulate multi-day timestamps
	// pinned cleanly away from UTC midnight so daily bucket boundaries are deterministic.
	now := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	targetTimes := []time.Time{
		now.AddDate(0, 0, -2),
		now.AddDate(0, 0, -1).Add(-2 * time.Hour),
		now.AddDate(0, 0, -1),
		now,
	}
	origManifests := []BackupManifest{m1, m2, m3, m4}
	newBases := make([]string, 4)
	for i, ts := range targetTimes {
		newBases[i] = "metis-" + ts.Format("20060102T150405Z")
	}
	renameMap := make(map[string]string, 4)
	for i, om := range origManifests {
		renameMap[om.DBFile] = newBases[i] + ".db"
	}

	// Copy into a clean staged dir with backdated names + updated DeltaBaseFile references.
	stagedBackupDir := t.TempDir()
	for i, om := range origManifests {
		loaded, err := loadAndValidateBackupManifest(filepath.Join(backupDir, om.DBFile))
		if err != nil {
			t.Fatal(err)
		}
		oldBase := strings.TrimSuffix(om.DBFile, ".db")
		newBase := newBases[i]

		loaded.DBFile = newBase + ".db"
		loaded.ManifestFile = newBase + ".manifest.json"
		loaded.Timestamp = targetTimes[i]
		if loaded.DeltaFile != "" {
			if err := copyAndSyncFile(
				filepath.Join(backupDir, loaded.DeltaFile),
				filepath.Join(stagedBackupDir, newBase+".rdelta.gz"),
				0600,
			); err != nil {
				t.Fatal(err)
			}
			loaded.DeltaFile = newBase + ".rdelta.gz"
			loaded.DeltaBaseFile = renameMap[loaded.DeltaBaseFile]
		} else {
			if err := copyAndSyncFile(
				filepath.Join(backupDir, oldBase+".db"),
				filepath.Join(stagedBackupDir, newBase+".db"),
				0600,
			); err != nil {
				t.Fatal(err)
			}
		}
		mb, err := json.MarshalIndent(loaded, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stagedBackupDir, newBase+".manifest.json"), mb, 0600); err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			if err := os.WriteFile(filepath.Join(stagedBackupDir, "manifest.json"), mb, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}

	removed := PruneBackups(stagedBackupDir, DesktopRetentionPolicy)
	if removed != 1 {
		t.Fatalf("expected PruneBackups to remove 1 middle snapshot (S2), removed=%d", removed)
	}

	// S2 must be completely gone (including .rdelta.gz and .manifest.json).
	if _, err := os.Stat(filepath.Join(stagedBackupDir, newBases[1]+".rdelta.gz")); !os.IsNotExist(err) {
		t.Fatalf("expected pruned snapshot %s.rdelta.gz removed", newBases[1])
	}
	if _, err := os.Stat(filepath.Join(stagedBackupDir, newBases[1]+".manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("expected pruned snapshot %s.manifest.json removed", newBases[1])
	}

	// S1 must now be re-parented directly to S3!
	s1After, err := loadAndValidateBackupManifest(filepath.Join(stagedBackupDir, newBases[0]+".db"))
	if err != nil {
		t.Fatal(err)
	}
	if s1After.DeltaBaseFile != newBases[2]+".db" {
		t.Fatalf("expected S1 re-parented to %s.db, got %q", newBases[2], s1After.DeltaBaseFile)
	}

	// Restoring S1 after middle-node pruning must succeed and pass DoctorVerify!
	restoreDir := t.TempDir()
	if err := Restore(filepath.Join(stagedBackupDir, newBases[0]+".db"), "", restoreDir); err != nil {
		t.Fatalf("Restore(S1) after middle-node prune failed: %v", err)
	}
	restored, err := Open(ctx, restoreDir, filepath.Join(restoreDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()

	if _, err := restored.GetPageByID(ctx, ws.ID, p1.ID); err != nil {
		t.Fatalf("expected p1 in restored S1: %v", err)
	}
	if _, err := restored.GetPageByID(ctx, ws.ID, p2.ID); err == nil {
		t.Fatalf("did not expect p2 in restored S1")
	}
	if _, err := restored.GetPageByID(ctx, ws.ID, p3.ID); err == nil {
		t.Fatalf("did not expect p3 in restored S1")
	}
	if _, err := restored.GetPageByID(ctx, ws.ID, p4.ID); err == nil {
		t.Fatalf("did not expect p4 in restored S1")
	}
	doc, err := restored.DoctorVerify(ctx)
	if err != nil || !doc.IntegrityOK || !doc.ChecksumsOK || !doc.SchemaOK || !doc.FTS5OK || !doc.AuditChainOK {
		t.Fatalf("DoctorVerify after re-parented restore failed: %+v err=%v", doc, err)
	}
}

func TestContentFingerprintTracksUserContentOnly(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	st, err := Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "fp@local.metis", "hash", "FP Owner")
	if err != nil {
		t.Fatal(err)
	}

	fp0, err := st.ContentFingerprint(ctx)
	if err != nil || fp0 == "" {
		t.Fatalf("initial ContentFingerprint failed: fp=%q err=%v", fp0, err)
	}

	// Operational/housekeeping writes must NOT alter ContentFingerprint.
	now := time.Now().UTC()
	if _, err := st.EnqueueJob(ctx, &ws.ID, "backup", "{}", now, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession(ctx, owner.ID, "session-hash-fp", &ws.ID, 1, nil, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.AppendAuditEvent(ctx, tx, AuditEventInput{
			WorkspaceID: ws.ID,
			ActorID:     owner.ID,
			ActorKind:   "user",
			Action:      "auth.login",
			TargetType:  "session",
			Outcome:     "allow",
			CreatedAt:   now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	fpAfterHousekeeping, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fpAfterHousekeeping != fp0 {
		t.Fatalf("ContentFingerprint changed after operational writes: got %s, want %s", fpAfterHousekeeping, fp0)
	}

	// Creating a page MUST change ContentFingerprint.
	p, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "FP Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	fpAfterPage, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fpAfterPage == fp0 {
		t.Fatal("expected ContentFingerprint to change after CreatePage")
	}

	// Adding a block MUST change ContentFingerprint.
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          "01900000-0000-7000-8000-000000000099",
			WorkspaceID: ws.ID,
			PageID:      p.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"hello"}]}`,
			PlainText:   "hello",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now.Add(time.Second),
			UpdatedAt:   now.Add(time.Second),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fpAfterBlock, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fpAfterBlock == fpAfterPage {
		t.Fatal("expected ContentFingerprint to change after InsertBlockTx")
	}

	// Creating a collection MUST change ContentFingerprint.
	if _, _, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "FP Tasks",
		RowIDPrefix: "FPT",
		CreatedBy:   owner.ID,
	}); err != nil {
		t.Fatal(err)
	}
	fpAfterCollection, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fpAfterCollection == fpAfterBlock {
		t.Fatal("expected ContentFingerprint to change after CreateCollection")
	}
}
