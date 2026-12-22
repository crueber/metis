package page

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func setupMergeDiffTestEnv(t *testing.T) (*store.Store, *Service, *LeaseManager, store.User, store.Workspace, store.Page, func(time.Duration)) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(ctx, tmp, filepath.Join(tmp, "merge-diff.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	u, err := st.CreateUser(ctx, "merge@acme.test", "hash", "Merge User", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "merge-ws", "Merge WS", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Initial Title",
		CreatedBy:   u.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	clock := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	lm := NewLeaseManager(st, func() time.Time { return clock })
	svc := NewService(st, lm)
	svc.Now = func() time.Time { return clock }
	advance := func(d time.Duration) {
		clock = clock.Add(d)
	}
	return st, svc, lm, u, ws, pg, advance
}

func TestMergeSpans3WayDisjointAndFormatting(t *testing.T) {
	mentionID := ids.New()
	base := []block.Span{
		{T: block.SpanText, V: "Hello "},
		{T: block.SpanText, V: "bold", M: []string{"b"}},
		{T: block.SpanText, V: " "},
		{T: block.SpanMention, V: "@Alice", ID: mentionID},
		{T: block.SpanText, V: " world"},
	}

	// 1. Mine identical to base -> returns cur
	curOnly := []block.Span{
		{T: block.SpanText, V: "Hi "},
		{T: block.SpanText, V: "bold", M: []string{"b"}},
		{T: block.SpanText, V: " "},
		{T: block.SpanMention, V: "@Alice", ID: mentionID},
		{T: block.SpanText, V: " world"},
	}
	got, ok := MergeSpans3Way(base, curOnly, base)
	if !ok || block.PlainText(got) != "Hi bold @Alice world" {
		t.Fatalf("mine==base: ok=%v got=%+v", ok, got)
	}

	// 2. Identical edit on both sides -> returns cur
	got, ok = MergeSpans3Way(base, curOnly, curOnly)
	if !ok || block.PlainText(got) != "Hi bold @Alice world" {
		t.Fatalf("cur==mine: ok=%v got=%+v", ok, got)
	}

	// 3. Disjoint prefix (cur) + suffix (mine) preserving bold & mention in middle
	mineSuffix := []block.Span{
		{T: block.SpanText, V: "Hello "},
		{T: block.SpanText, V: "bold", M: []string{"b"}},
		{T: block.SpanText, V: " "},
		{T: block.SpanMention, V: "@Alice", ID: mentionID},
		{T: block.SpanText, V: " universe!"},
	}
	got, ok = MergeSpans3Way(base, curOnly, mineSuffix)
	if !ok {
		t.Fatal("expected disjoint prefix+suffix merge to succeed")
	}
	if pt := block.PlainText(got); pt != "Hi bold @Alice universe!" {
		t.Fatalf("merged plain text = %q, want %q", pt, "Hi bold @Alice universe!")
	}
	if len(got) != 5 || !slices.Equal(got[1].M, []string{"b"}) || got[3].T != block.SpanMention || got[3].ID != mentionID {
		t.Fatalf("formatting/mention lost in merge: %+v", got)
	}

	// 4. Style-only edit on one word (cur) + disjoint text edit (mine)
	styleBase := []block.Span{{T: block.SpanText, V: "Alpha beta gamma"}}
	styleCur := []block.Span{
		{T: block.SpanText, V: "Alpha "},
		{T: block.SpanText, V: "beta", M: []string{"i"}},
		{T: block.SpanText, V: " gamma"},
	}
	styleMine := []block.Span{{T: block.SpanText, V: "Alpha beta gamma!"}}
	got, ok = MergeSpans3Way(styleBase, styleCur, styleMine)
	if !ok {
		t.Fatal("expected style-only + disjoint text edit to merge")
	}
	if pt := block.PlainText(got); pt != "Alpha beta gamma!" {
		t.Fatalf("style merge plain text = %q", pt)
	}
	if len(got) != 3 || !slices.Equal(got[1].M, []string{"i"}) || got[1].V != "beta" {
		t.Fatalf("style not preserved in merge: %+v", got)
	}
}

func TestMergeSpans3WayConflictsFailClosed(t *testing.T) {
	base := []block.Span{{T: block.SpanText, V: "The quick fox"}}

	// 1. Overlapping word replacements
	cur := []block.Span{{T: block.SpanText, V: "The brown fox"}}
	mine := []block.Span{{T: block.SpanText, V: "The clever fox"}}
	if got, ok := MergeSpans3Way(base, cur, mine); ok {
		t.Fatalf("expected conflict on overlapping edits, got %+v", got)
	}

	// 2. Both sides insert at exact same offset [4, 4) with different content
	insCur := []block.Span{{T: block.SpanText, V: "The very quick fox"}}
	insMine := []block.Span{{T: block.SpanText, V: "The super quick fox"}}
	if got, ok := MergeSpans3Way(base, insCur, insMine); ok {
		t.Fatalf("expected conflict on same-offset inserts, got %+v", got)
	}

	// 3. Style edit overlapping text edit on same word
	styleCur := []block.Span{
		{T: block.SpanText, V: "The "},
		{T: block.SpanText, V: "quick", M: []string{"b"}},
		{T: block.SpanText, V: " fox"},
	}
	textMine := []block.Span{{T: block.SpanText, V: "The slow fox"}}
	if got, ok := MergeSpans3Way(base, styleCur, textMine); ok {
		t.Fatalf("expected conflict between style and text edit on same word, got %+v", got)
	}

	// 4. Link href change vs link text change
	linkBase := []block.Span{{T: block.SpanLink, V: "click here", Href: "https://a.example"}}
	linkCur := []block.Span{{T: block.SpanLink, V: "click here", Href: "https://b.example"}}
	linkMine := []block.Span{{T: block.SpanLink, V: "tap here", Href: "https://a.example"}}
	if got, ok := MergeSpans3Way(linkBase, linkCur, linkMine); ok {
		t.Fatalf("expected conflict on concurrent link href & text change, got %+v", got)
	}
}

func TestMergeProps3WayDisjointAndConflict(t *testing.T) {
	baseJSON := `{"checked":false,"text":[{"t":"text","v":"Buy milk today"}],"props_schema_version":1}`
	curJSON := `{"checked":true,"text":[{"t":"text","v":"Buy oat milk today"}],"props_schema_version":1}`

	// Disjoint text edit (patch touches "text" at the end while cur toggled "checked" and edited "milk"->"oat milk")
	merged, conflicts, ok := MergeProps3Way(baseJSON, curJSON, map[string]any{
		"text": []map[string]any{{"t": "text", "v": "Buy milk tomorrow"}},
	})
	if !ok || len(conflicts) != 0 {
		t.Fatalf("expected disjoint props+text merge, ok=%v conflicts=%v", ok, conflicts)
	}
	if merged["checked"] != true {
		t.Fatalf("expected checked=true preserved from cur, got %v", merged["checked"])
	}
	mergedSpans, _ := merged["text"].([]block.Span)
	if pt := block.PlainText(mergedSpans); pt != "Buy oat milk tomorrow" {
		t.Fatalf("expected merged text %q, got %q", "Buy oat milk tomorrow", pt)
	}

	// Conflicting key ("checked" toggled differently)
	_, conflicts, ok = MergeProps3Way(baseJSON, curJSON, map[string]any{
		"checked": false,
	})
	if ok || !slices.Equal(conflicts, []string{"checked"}) {
		t.Fatalf("expected conflict on checked, ok=%v conflicts=%v", ok, conflicts)
	}

	// Disjoint non-text keys on code block
	codeBase := `{"language":"go","code":"x := 1","props_schema_version":1}`
	codeCur := `{"language":"rust","code":"x := 1","props_schema_version":1}`
	mergedCode, conflicts, ok := MergeProps3Way(codeBase, codeCur, map[string]any{
		"caption": "example",
	})
	if !ok || len(conflicts) != 0 {
		t.Fatalf("expected disjoint code props merge, ok=%v conflicts=%v", ok, conflicts)
	}
	if mergedCode["language"] != "rust" || mergedCode["caption"] != "example" {
		t.Fatalf("unexpected merged code props: %+v", mergedCode)
	}
}

func TestApplyBatchUpdateText3WayMergeAndMissingHistory(t *testing.T) {
	ctx := context.Background()
	st, svc, lm, u, ws, pg, advance := setupMergeDiffTestEnv(t)

	bID := ids.New()
	res1, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-a",
		BaseVersion: int64(pg.Version),
		Ops: []Op{{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: bID,
			Type:          block.TypeParagraph,
			Props:         json.RawMessage(`{"text":[{"t":"text","v":"Hello "},{"t":"text","v":"world","m":["b"]},{"t":"text","v":" today"}]}`),
		}},
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}

	// Tab A updates prefix (v1 -> v2)
	advance(time.Second)
	leaseA, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", u.ID, u.DisplayName, "tab-a")
	if err != nil {
		t.Fatalf("leaseA: %v", err)
	}
	res2, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-a",
		BaseVersion: res1.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_text",
			BlockID:      bID,
			BlockVersion: 1,
			LeaseID:      leaseA.ID,
			Spans: []block.Span{
				{T: block.SpanText, V: "Hi "},
				{T: block.SpanText, V: "world", M: []string{"b"}},
				{T: block.SpanText, V: " today"},
			},
		}},
	})
	if err != nil {
		t.Fatalf("update_text A: %v", err)
	}

	// Tab B sends stale update_text based on BlockVersion=1 editing the suffix -> should 3-way merge!
	advance(time.Second)
	res3, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-b",
		BaseVersion: res1.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_text",
			BlockID:      bID,
			BlockVersion: 1,
			LeaseID:      leaseA.ID,
			Spans: []block.Span{
				{T: block.SpanText, V: "Hello "},
				{T: block.SpanText, V: "world", M: []string{"b"}},
				{T: block.SpanText, V: " tomorrow!"},
			},
		}},
	})
	if err != nil {
		t.Fatalf("disjoint stale update_text should merge, got err=%v resp=%+v", err, res3)
	}
	if len(res3.Applied) != 1 || !res3.Applied[0].Merged || res3.Applied[0].BlockVersion != 3 || len(res3.Applied[0].MergedProps) == 0 {
		t.Fatalf("expected Merged=true, BlockVersion=3, MergedProps set; got %+v", res3.Applied)
	}
	snap, err := svc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
	if err != nil || len(snap.Blocks) != 1 {
		t.Fatalf("GetSnapshot: %v", err)
	}
	if snap.Blocks[0].PlainText != "Hi world tomorrow!" {
		t.Fatalf("expected merged plain text %q, got %q", "Hi world tomorrow!", snap.Blocks[0].PlainText)
	}

	// Stale overlapping edit based on BlockVersion=1 -> MUST reject with ErrTextConflict!
	advance(time.Second)
	_, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-c",
		BaseVersion: res1.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_text",
			BlockID:      bID,
			BlockVersion: 1,
			LeaseID:      leaseA.ID,
			Spans: []block.Span{
				{T: block.SpanText, V: "Hey "},
				{T: block.SpanText, V: "world", M: []string{"b"}},
				{T: block.SpanText, V: " today"},
			},
		}},
	})
	if !errors.Is(err, ErrTextConflict) {
		t.Fatalf("expected ErrTextConflict on overlapping stale edit, got %v", err)
	}

	// Delete a revision row from DB to simulate missing history -> fail closed!
	if _, err := st.Writer().ExecContext(ctx, `DELETE FROM block_revision WHERE page_id = ? AND block_id = ? AND block_version = 2;`, pg.ID, bID); err != nil {
		t.Fatalf("delete revision: %v", err)
	}
	_, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-d",
		BaseVersion: res2.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_text",
			BlockID:      bID,
			BlockVersion: 1,
			LeaseID:      leaseA.ID,
			Spans:        []block.Span{{T: block.SpanText, V: "Hello world today?"}},
		}},
	})
	if !errors.Is(err, ErrTextConflict) {
		t.Fatalf("expected ErrTextConflict when revision history has gap, got %v", err)
	}
}

func TestApplyBatchUpdateProps3WayMerge(t *testing.T) {
	ctx := context.Background()
	_, svc, _, u, ws, pg, advance := setupMergeDiffTestEnv(t)

	bID := ids.New()
	res1, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1",
		BaseVersion: int64(pg.Version),
		Ops: []Op{{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: bID,
			Type:          block.TypeCode,
			Props:         json.RawMessage(`{"language":"go","code":"fmt.Println(1)"}`),
		}},
	})
	if err != nil {
		t.Fatalf("insert code: %v", err)
	}

	// Client 1 updates language (v1 -> v2)
	advance(time.Second)
	_, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1",
		BaseVersion: res1.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      bID,
			BlockVersion: 1,
			Patch:        json.RawMessage(`{"language":"python"}`),
		}},
	})
	if err != nil {
		t.Fatalf("update language: %v", err)
	}

	// Client 2 sends stale BlockVersion=1 patching caption -> merges cleanly!
	advance(time.Second)
	res3, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-2",
		BaseVersion: res1.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      bID,
			BlockVersion: 1,
			Patch:        json.RawMessage(`{"caption":"Greeting"}`),
		}},
	})
	if err != nil {
		t.Fatalf("disjoint update_props should merge: %v", err)
	}
	if !res3.Applied[0].Merged || res3.Applied[0].BlockVersion != 3 {
		t.Fatalf("expected Merged=true, BlockVersion=3; got %+v", res3.Applied[0])
	}
	snap, _ := svc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
	if !strings.Contains(snap.Blocks[0].Props, `"language":"python"`) || !strings.Contains(snap.Blocks[0].Props, `"caption":"Greeting"`) {
		t.Fatalf("merged props missing fields: %s", snap.Blocks[0].Props)
	}

	// Client 3 sends stale BlockVersion=1 patching language -> conflicts!
	_, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-3",
		BaseVersion: res1.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      bID,
			BlockVersion: 1,
			Patch:        json.RawMessage(`{"language":"rust"}`),
		}},
	})
	if !errors.Is(err, ErrPropsConflict) {
		t.Fatalf("expected ErrPropsConflict on overlapping props key, got %v", err)
	}
}

func TestApplyBatchStructuralRebaseVsStalePage(t *testing.T) {
	ctx := context.Background()
	_, svc, lm, u, ws, pg, advance := setupMergeDiffTestEnv(t)

	b1 := ids.New()
	b2 := ids.New()
	b2Child := ids.New()
	res1, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1",
		BaseVersion: int64(pg.Version),
		Ops: []Op{
			{OpID: ids.New(), Kind: "insert", ClientBlockID: b1, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"One"}]}`)},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: b2, AfterID: &b1, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Two"}]}`)},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: b2Child, ParentID: &b2, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Child"}]}`)},
		},
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Intervening non-structural edit on b1
	advance(time.Second)
	lease1, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b1, "text", u.ID, u.DisplayName, "tab-1")
	if err != nil {
		t.Fatalf("lease1: %v", err)
	}
	res2, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1",
		BaseVersion: res1.PageVersion,
		Ops: []Op{{
			OpID: ids.New(), Kind: "update_text", BlockID: b1, BlockVersion: 1, LeaseID: lease1.ID,
			Spans: []block.Span{{T: block.SpanText, V: "One edited"}},
		}},
	})
	if err != nil {
		t.Fatalf("update_text b1: %v", err)
	}

	// 1. Structural insert after b2 with stale BaseVersion=res1.PageVersion -> disjoint from b1 -> rebases!
	b3 := ids.New()
	res3, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-2",
		BaseVersion: res1.PageVersion,
		Ops: []Op{{
			OpID: ids.New(), Kind: "insert", ClientBlockID: b3, AfterID: &b2,
			Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Three"}]}`),
		}},
	})
	if err != nil {
		t.Fatalf("expected disjoint structural insert to rebase, got %v", err)
	}
	if res3.PageVersion != res2.PageVersion+1 {
		t.Fatalf("expected rebased PageVersion=%d, got %d", res2.PageVersion+1, res3.PageVersion)
	}

	// 2. Structural insert after b3 with BaseVersion=res1.PageVersion (intervening insert b3 happened!) -> ErrStalePage!
	b4 := ids.New()
	_, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-2",
		BaseVersion: res1.PageVersion,
		Ops: []Op{{
			OpID: ids.New(), Kind: "insert", ClientBlockID: b4, AfterID: &b2,
			Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Four"}]}`),
		}},
	})
	if !errors.Is(err, ErrStalePage) {
		t.Fatalf("expected ErrStalePage when intervening structural insert occurred, got %v", err)
	}

	// 3. Intervening update_text on b2Child, then stale subtree delete of b2 -> must fail closed with ErrStalePage!
	leaseChild, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b2Child, "text", u.ID, u.DisplayName, "tab-1")
	if err != nil {
		t.Fatalf("leaseChild: %v", err)
	}
	_, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1",
		BaseVersion: res3.PageVersion,
		Ops: []Op{{
			OpID: ids.New(), Kind: "update_text", BlockID: b2Child, BlockVersion: 1, LeaseID: leaseChild.ID,
			Spans: []block.Span{{T: block.SpanText, V: "Child edited"}},
		}},
	})
	if err != nil {
		t.Fatalf("update_text b2Child: %v", err)
	}
	_, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-2",
		BaseVersion: res3.PageVersion,
		Ops:         []Op{{OpID: ids.New(), Kind: "delete", BlockID: b2}},
	})
	if !errors.Is(err, ErrStalePage) {
		t.Fatalf("expected ErrStalePage when deleting subtree with edited descendant, got %v", err)
	}

	// 4. Stale delete of b1 (unrelated to b2Child edit) -> rebases cleanly!
	_, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-2",
		BaseVersion: res3.PageVersion,
		Ops:         []Op{{OpID: ids.New(), Kind: "delete", BlockID: b1}},
	})
	if err != nil {
		t.Fatalf("expected disjoint delete of b1 to rebase, got %v", err)
	}
}

func TestPageMetaRevisionSessionsReconstructAndRestore(t *testing.T) {
	ctx := context.Background()
	st, svc, _, u, ws, pg, advance := setupMergeDiffTestEnv(t)

	// v2: insert block b1 at t=0
	b1 := ids.New()
	res2, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1",
		BaseVersion: int64(pg.Version),
		Ops: []Op{{
			OpID: ids.New(), Kind: "insert", ClientBlockID: b1,
			Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Body v2"}]}`),
		}},
	})
	if err != nil {
		t.Fatalf("insert b1: %v", err)
	}

	// v3 (10m later): rename page -> "Renamed Title"
	advance(10 * time.Minute)
	pgV3, err := st.RenamePageByActor(ctx, ws.ID, pg.ID, "Renamed Title", u.ID, svc.nowUTC(), u.ID)
	if err != nil {
		t.Fatalf("RenamePageByActor: %v", err)
	}

	// v4 (10m later): set icon -> "🚀"
	advance(10 * time.Minute)
	icon := "🚀"
	pgV4, err := st.UpdatePageIconByActor(ctx, ws.ID, pg.ID, &icon, u.ID, svc.nowUTC(), u.ID)
	if err != nil {
		t.Fatalf("UpdatePageIconByActor: %v", err)
	}

	// v5 (10m later): set cover
	advance(10 * time.Minute)
	cover := `{"type":"color","value":"blue"}`
	pgV5, err := st.UpdatePageCoverByActor(ctx, ws.ID, pg.ID, &cover, u.ID, svc.nowUTC(), u.ID)
	if err != nil {
		t.Fatalf("UpdatePageCoverByActor: %v", err)
	}

	// Verify ListRevisionSessions includes meta revisions, newest-first, Version == EndPageVersion
	sessions, err := svc.ListRevisionSessions(ctx, ws.ID, pg.ID, DefaultRevisionSessionGap)
	if err != nil {
		t.Fatalf("ListRevisionSessions: %v", err)
	}
	if len(sessions) != 4 {
		t.Fatalf("expected 4 sessions (1 block + 3 meta), got %d: %+v", len(sessions), sessions)
	}
	wantVers := []int{pgV5.Version, pgV4.Version, pgV3.Version, int(res2.PageVersion)}
	for i, wv := range wantVers {
		if sessions[i].Version != wv || sessions[i].EndPageVersion != int64(wv) {
			t.Fatalf("session[%d] version mismatch: got version=%d end=%d, want %d", i, sessions[i].Version, sessions[i].EndPageVersion, wv)
		}
	}

	// ReconstructPageMetaAtVersion across v1..v5
	wantMeta := map[int64]PageMetaSnapshot{
		1:                   {Title: "Initial Title", Icon: "", Cover: ""},
		res2.PageVersion:    {Title: "Initial Title", Icon: "", Cover: ""},
		int64(pgV3.Version): {Title: "Renamed Title", Icon: "", Cover: ""},
		int64(pgV4.Version): {Title: "Renamed Title", Icon: "🚀", Cover: ""},
		int64(pgV5.Version): {Title: "Renamed Title", Icon: "🚀", Cover: cover},
	}
	for ver, want := range wantMeta {
		got, err := svc.ReconstructPageMetaAtVersion(ctx, ws.ID, pg.ID, ver)
		if err != nil {
			t.Fatalf("ReconstructPageMetaAtVersion(v%d): %v", ver, err)
		}
		if got != want {
			t.Fatalf("meta at v%d: got %+v, want %+v", ver, got, want)
		}
	}

	// RestoreToVersion(v1) restores blocks AND clears Title/Icon/Cover back to v1!
	advance(10 * time.Minute)
	restoredVer, err := svc.RestoreToVersion(ctx, ws.ID, pg.ID, 1, u.ID)
	if err != nil {
		t.Fatalf("RestoreToVersion(v1): %v", err)
	}
	curPg, err := st.GetPageByID(ctx, ws.ID, pg.ID)
	if err != nil {
		t.Fatalf("GetPageByID: %v", err)
	}
	if curPg.Title != "Initial Title" || curPg.Icon != nil || curPg.Cover != nil {
		t.Fatalf("expected metadata restored to v1, got title=%q icon=%v cover=%v", curPg.Title, curPg.Icon, curPg.Cover)
	}
	snap, err := svc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
	if err != nil || len(snap.Blocks) != 0 {
		t.Fatalf("expected 0 blocks at v1 restore, got %d err=%v", len(snap.Blocks), err)
	}

	// Verify v5 is still reconstructible after restore
	gotV5, err := svc.ReconstructPageMetaAtVersion(ctx, ws.ID, pg.ID, int64(pgV5.Version))
	if err != nil || gotV5 != wantMeta[int64(pgV5.Version)] {
		t.Fatalf("expected v5 meta still reconstructible after restore, got %+v err=%v", gotV5, err)
	}
	// Restore back to v5 -> brings back blocks and Title/Icon/Cover
	advance(10 * time.Minute)
	reRestoredVer, err := svc.RestoreToVersion(ctx, ws.ID, pg.ID, int64(pgV5.Version), u.ID)
	if err != nil || reRestoredVer <= restoredVer {
		t.Fatalf("RestoreToVersion(v5): ver=%d err=%v", reRestoredVer, err)
	}
	curPg2, _ := st.GetPageByID(ctx, ws.ID, pg.ID)
	if curPg2.Title != "Renamed Title" || derefStr(curPg2.Icon) != "🚀" || derefStr(curPg2.Cover) != cover {
		t.Fatalf("expected v5 metadata re-restored, got title=%q icon=%v cover=%v", curPg2.Title, curPg2.Icon, curPg2.Cover)
	}
	snap2, _ := svc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
	if len(snap2.Blocks) != 1 || snap2.Blocks[0].PlainText != "Body v2" {
		t.Fatalf("expected Body v2 block re-restored, got %+v", snap2.Blocks)
	}
}

func TestDiffPageVersions(t *testing.T) {
	ctx := context.Background()
	st, svc, lm, u, ws, pg, advance := setupMergeDiffTestEnv(t)

	bKeep := ids.New()
	bMod := ids.New()
	bDel := ids.New()
	bCap := ids.New()

	// Build a 405-token string to test the 400-token cap fallback.
	var manyWords []string
	for i := 0; i < 405; i++ {
		manyWords = append(manyWords, fmt.Sprintf("w%d", i))
	}
	longBefore := strings.Join(manyWords, " ")
	longAfter := strings.Join(append(manyWords[:404], "CHANGED"), " ")

	resBase, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1",
		BaseVersion: int64(pg.Version),
		Ops: []Op{
			{OpID: ids.New(), Kind: "insert", ClientBlockID: bKeep, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Unchanged line"}]}`)},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: bMod, AfterID: &bKeep, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"The quick brown fox"}]}`)},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: bDel, AfterID: &bMod, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Removed line"}]}`)},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: bCap, AfterID: &bDel, Type: block.TypeParagraph, Props: json.RawMessage(fmt.Sprintf(`{"text":[{"t":"text","v":%q}]}`, longBefore))},
		},
	})
	if err != nil {
		t.Fatalf("seed diff blocks: %v", err)
	}

	// Rename page + modify bMod + delete bDel + insert bAdd + edit bCap (>400 tokens)
	advance(time.Second)
	pgRenamed, err := st.RenamePageByActor(ctx, ws.ID, pg.ID, "Updated Title", u.ID, svc.nowUTC(), u.ID)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	leaseMod, _ := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bMod, "text", u.ID, u.DisplayName, "tab-1")
	leaseCap, _ := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bCap, "text", u.ID, u.DisplayName, "tab-1")
	bAdd := ids.New()
	resTarget, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1",
		BaseVersion: int64(pgRenamed.Version),
		Ops: []Op{
			{OpID: ids.New(), Kind: "update_text", BlockID: bMod, BlockVersion: 1, LeaseID: leaseMod.ID, Spans: []block.Span{{T: block.SpanText, V: "The fast brown dog"}}},
			{OpID: ids.New(), Kind: "delete", BlockID: bDel},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: bAdd, AfterID: &bMod, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Added line"}]}`)},
			{OpID: ids.New(), Kind: "update_text", BlockID: bCap, BlockVersion: 1, LeaseID: leaseCap.ID, Spans: []block.Span{{T: block.SpanText, V: longAfter}}},
		},
	})
	if err != nil {
		t.Fatalf("target batch: %v", err)
	}

	diff, err := svc.DiffPageVersions(ctx, ws.ID, pg.ID, resBase.PageVersion, resTarget.PageVersion)
	if err != nil {
		t.Fatalf("DiffPageVersions: %v", err)
	}
	if diff.Summary.MetaChanged != 1 || diff.Summary.Unchanged != 1 || diff.Summary.Added != 1 || diff.Summary.Removed != 1 || diff.Summary.Modified != 2 {
		t.Fatalf("unexpected diff summary: %+v", diff.Summary)
	}
	if diff.MetaDiff[0].Field != "title" || !diff.MetaDiff[0].Changed || diff.MetaDiff[0].Before != "Initial Title" || diff.MetaDiff[0].After != "Updated Title" {
		t.Fatalf("unexpected title meta diff: %+v", diff.MetaDiff)
	}

	// Verify order: bKeep (unchanged), bMod (modified), bDel (removed), bAdd (added), bCap (modified, 400-token cap fallback)
	wantOrder := []struct {
		id   string
		kind string
	}{
		{bKeep, "unchanged"},
		{bMod, "modified"},
		{bDel, "removed"},
		{bAdd, "added"},
		{bCap, "modified"},
	}
	if len(diff.Blocks) != len(wantOrder) {
		t.Fatalf("expected %d diff blocks, got %d: %+v", len(wantOrder), len(diff.Blocks), diff.Blocks)
	}
	for i, w := range wantOrder {
		if diff.Blocks[i].ID != w.id || diff.Blocks[i].Kind != w.kind {
			t.Fatalf("diff.Blocks[%d] = (%s, %s), want (%s, %s)", i, diff.Blocks[i].ID, diff.Blocks[i].Kind, w.id, w.kind)
		}
	}

	// Verify word-level segments on bMod ("The quick brown fox" -> "The fast brown dog")
	modSegs := diff.Blocks[1].Segments
	var gotKinds []string
	var rebuiltAfter strings.Builder
	for _, seg := range modSegs {
		gotKinds = append(gotKinds, seg.Kind)
		if seg.Kind == "eq" || seg.Kind == "add" {
			rebuiltAfter.WriteString(seg.Text)
		}
	}
	if rebuiltAfter.String() != "The fast brown dog" {
		t.Fatalf("rebuilt after text from segments = %q, segs=%+v", rebuiltAfter.String(), modSegs)
	}
	if !slices.Contains(gotKinds, "del") || !slices.Contains(gotKinds, "add") || !slices.Contains(gotKinds, "eq") {
		t.Fatalf("expected eq/del/add segments on modified block, got %+v", modSegs)
	}

	// Verify >400-token block fell back to [del(before), add(after)]
	capSegs := diff.Blocks[4].Segments
	if len(capSegs) != 2 || capSegs[0].Kind != "del" || capSegs[0].Text != longBefore || capSegs[1].Kind != "add" || capSegs[1].Text != longAfter {
		t.Fatalf("expected 400-token cap fallback [del, add], got len=%d", len(capSegs))
	}
}
