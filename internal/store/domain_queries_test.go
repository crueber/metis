package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestDomainQueriesExportAndAuditRetention(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := Open(ctx, tmp, filepath.Join(tmp, "dq.db"), Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	u, err := st.CreateUser(ctx, "dq@acme.test", "hash", "DQ User", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "dq-ws", "DQ Workspace", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	wsIDs, err := st.ListActiveWorkspaceIDs(ctx)
	if err != nil || len(wsIDs) != 1 || wsIDs[0] != ws.ID {
		t.Fatalf("ListActiveWorkspaceIDs got %v err=%v", wsIDs, err)
	}
	if _, err := st.CountActiveJobsByKind(ctx, "audit_retention"); err != nil {
		t.Fatalf("CountActiveJobsByKind: %v", err)
	}

	coll, hostPg, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Items",
		RowIDPrefix: "ITM",
		CreatedBy:   u.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	props, err := st.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil || len(props) < 2 {
		t.Fatalf("ListProperties: len=%d err=%v", len(props), err)
	}
	var textProp Property
	for _, p := range props {
		if p.Type != "title" {
			textProp = p
			break
		}
	}

	row, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Row One", u.ID, nil, now)
	if err != nil {
		t.Fatalf("CreateCollectionRow: %v", err)
	}

	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		gp, err := st.GetPropertyTx(ctx, tx, ws.ID, textProp.ID)
		if err != nil || gp.ID != textProp.ID {
			t.Fatalf("GetPropertyTx: %v", err)
		}
		gcp, err := st.GetCollectionPropertyTx(ctx, tx, ws.ID, coll.ID, textProp.ID)
		if err != nil || gcp.ID != textProp.ID {
			t.Fatalf("GetCollectionPropertyTx: %v", err)
		}
		if err := st.UpdatePropertyTypeTx(ctx, tx, ws.ID, coll.ID, textProp.ID, "text", now); err != nil {
			t.Fatalf("UpdatePropertyTypeTx: %v", err)
		}
		cid, err := st.GetRowPageCollectionTx(ctx, tx, ws.ID, row.Page.ID)
		if err != nil || cid != coll.ID {
			t.Fatalf("GetRowPageCollectionTx: cid=%q err=%v", cid, err)
		}
		stText := "hello"
		ver, err := st.UpsertRowCellValueTx(ctx, tx, ws.ID, row.Page.ID, textProp.ID, `"hello"`, &stText, nil, nil, 0, "", u.ID, now)
		if err != nil || ver < 1 {
			t.Fatalf("UpsertRowCellValueTx: ver=%d err=%v", ver, err)
		}
		v, title, arch, del, err := st.GetPageHeaderTx(ctx, tx, ws.ID, hostPg.ID)
		if err != nil || v < 1 || title == "" || arch || del {
			t.Fatalf("GetPageHeaderTx: v=%d title=%q arch=%v del=%v err=%v", v, title, arch, del, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("WithTx props/row: %v", err)
	}

	cells, err := st.ListRowCellValues(ctx, ws.ID, row.Page.ID)
	if err != nil || len(cells) == 0 {
		t.Fatalf("ListRowCellValues: len=%d err=%v", len(cells), err)
	}

	// Block hierarchy + cycle/depth/shift + revision restore store helpers
	b1 := Block{ID: ids.New(), WorkspaceID: ws.ID, PageID: hostPg.ID, Depth: 0, OrderKey: "0001", Type: "paragraph", Props: `{"text":[]}`, PlainText: "Root", Version: 1, CreatedBy: u.ID, UpdatedBy: u.ID, CreatedAt: now, UpdatedAt: now}
	b2 := Block{ID: ids.New(), WorkspaceID: ws.ID, PageID: hostPg.ID, ParentBlockID: &b1.ID, Depth: 1, OrderKey: "0001", Type: "paragraph", Props: `{"text":[]}`, PlainText: "Child", Version: 1, CreatedBy: u.ID, UpdatedBy: u.ID, CreatedAt: now, UpdatedAt: now}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := st.InsertBlockTx(ctx, tx, b1); err != nil {
			return err
		}
		if _, err := st.InsertBlockTx(ctx, tx, b2); err != nil {
			return err
		}
		cyc, err := st.BlockWouldCreateCycleTx(ctx, tx, hostPg.ID, b1.ID, b2.ID)
		if err != nil || !cyc {
			t.Fatalf("expected cycle=true, got %v err=%v", cyc, err)
		}
		relD, err := st.BlockMaxSubtreeRelativeDepthTx(ctx, tx, hostPg.ID, b1.ID, 0)
		if err != nil || relD != 1 {
			t.Fatalf("expected relDepth=1, got %d err=%v", relD, err)
		}
		if err := st.ShiftBlockDescendantsDepthTx(ctx, tx, hostPg.ID, b1.ID, 1, u.ID, now); err != nil {
			return err
		}
		if err := st.SetBlockScratchOrderKeyTx(ctx, tx, hostPg.ID, b2.ID); err != nil {
			return err
		}
		if err := st.SoftDeleteBlockVersionedTx(ctx, tx, hostPg.ID, b2.ID, 2, u.ID, now); err != nil {
			return err
		}
		b2.Version = 3
		if err := st.RestoreBlockStateTx(ctx, tx, b2, u.ID, now); err != nil {
			return err
		}
		all, err := st.ListAllPageBlocksTx(ctx, tx, hostPg.ID)
		if err != nil || len(all) != 2 {
			t.Fatalf("ListAllPageBlocksTx got %d err=%v", len(all), err)
		}
		return nil
	}); err != nil {
		t.Fatalf("WithTx blocks: %v", err)
	}

	if cnt, err := st.CountLiveBlocksByPage(ctx, hostPg.ID); err != nil || cnt != 2 {
		t.Fatalf("CountLiveBlocksByPage got %d err=%v", cnt, err)
	}
	if st.GetPageVersion(ctx, hostPg.ID) < 1 || st.GetWorkspaceTreeVersion(ctx, ws.ID) < 0 {
		t.Fatal("unexpected version getter return")
	}
	if st.CountUnreadNotificationsForUser(ctx, u.ID) != 0 {
		t.Fatal("expected 0 unread notifications")
	}
	if st.IsSessionActive(ctx, "no-session", u.ID, now) {
		t.Fatal("expected inactive session")
	}

	// Threads + ListThreadComments
	opID := ids.New()
	th, err := st.CreateThread(ctx, ws.ID, hostPg.ID, &b1.ID, `{}`, `[{"t":"text","v":"Hi"}]`, "Hi", u.ID, &opID, now)
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	cms, err := st.ListThreadComments(ctx, ws.ID, th.ID)
	if err != nil || len(cms) != 1 {
		t.Fatalf("ListThreadComments got %d err=%v", len(cms), err)
	}

	// Streaming workspace export JSON & row cap
	var buf bytes.Buffer
	pages, _, err := st.StreamWorkspaceExportJSON(ctx, ws.ID, &buf, 1000)
	if err != nil || len(pages) < 2 || !json.Valid(buf.Bytes()) {
		t.Fatalf("StreamWorkspaceExportJSON err=%v pages=%d valid=%v", err, len(pages), json.Valid(buf.Bytes()))
	}
	buf.Reset()
	if _, _, err := st.StreamWorkspaceExportJSON(ctx, ws.ID, &buf, 1); err != ErrExportTooLarge {
		t.Fatalf("expected ErrExportTooLarge, got %v", err)
	}

	// Audit retention prune + pseudonymize + VerifyAuditChain
	for _, tc := range []struct {
		act string
		at  time.Time
	}{
		{"old", now.AddDate(0, 0, -400)},
		{"mid", now.AddDate(0, 0, -120)},
		{"fresh", now.Add(-time.Hour)},
	} {
		if _, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
			WorkspaceID: ws.ID,
			ActorID:     u.ID,
			ActorKind:   "user",
			Action:      tc.act,
			TargetType:  "workspace",
			TargetID:    ws.ID,
			Outcome:     "allow",
			IP:          "198.51.100.10",
			UserAgent:   "Test/1.0",
			CreatedAt:   tc.at,
		}); err != nil {
			t.Fatalf("AppendAuditEvent: %v", err)
		}
	}
	ret, err := st.PruneAndPseudonymizeAuditEvents(ctx, now.AddDate(0, 0, -90), now.AddDate(0, 0, -365))
	if err != nil || ret.Pruned < 1 || ret.Pseudonymized < 1 {
		t.Fatalf("PruneAndPseudonymizeAuditEvents: ret=%+v err=%v", ret, err)
	}
	if ok, err := st.VerifyAuditChain(ctx); err != nil || !ok {
		t.Fatalf("VerifyAuditChain ok=%v err=%v", ok, err)
	}
	// SoftDeleteUnreferencedFileTx smoke
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		return st.SoftDeleteUnreferencedFileTx(ctx, tx, ws.ID, "nonexistent-file", now)
	}); err != nil {
		t.Fatalf("SoftDeleteUnreferencedFileTx smoke: %v", err)
	}
}
