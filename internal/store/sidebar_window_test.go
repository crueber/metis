package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/store"
)

func TestListSidebarChildPagesPaginationAndHasChildren(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	owner, err := st.CreateUser(ctx, "win-owner@example.com", "Window Owner", "hash", true)
	if err != nil {
		t.Fatalf("CreateUser owner: %v", err)
	}
	other, err := st.CreateUser(ctx, "win-other@example.com", "Window Other", "hash", true)
	if err != nil {
		t.Fatalf("CreateUser other: %v", err)
	}
	ws, err := st.CreateWorkspaceWithKind(ctx, "win-pag", "Window Pagination", owner.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	otherMem, err := st.UpsertWorkspaceMembership(ctx, ws.ID, other.ID, "member", owner.ID, time.Now().UTC())
	if err != nil {
		t.Fatalf("UpsertWorkspaceMembership: %v", err)
	}

	var roots []store.Page
	for i := 0; i < 4; i++ {
		pg, err := st.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID: ws.ID,
			Title:       fmt.Sprintf("Root %02d", i),
			CreatedBy:   owner.ID,
		})
		if err != nil {
			t.Fatalf("CreatePage root %d: %v", i, err)
		}
		roots = append(roots, pg)
	}

	// Root 0 gets one live doc child.
	_, err = st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &roots[0].ID,
		Title:        "Root 0 Live Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage child 0: %v", err)
	}

	// Root 1 gets only deleted and row children -> HasChildren must remain false.
	delChild, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &roots[1].ID,
		Title:        "Deleted Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage delChild: %v", err)
	}
	if err := st.DeletePageSoft(ctx, ws.ID, delChild.ID, owner.ID, time.Now().UTC()); err != nil {
		t.Fatalf("DeletePageSoft: %v", err)
	}
	_, err = st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &roots[1].ID,
		Kind:         "row",
		Title:        "Row Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage rowChild: %v", err)
	}

	// Root 2 gets only a private child owned by otherMem -> HasChildren must be false for owner, true for other.
	_, err = st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   ws.ID,
		ParentPageID:  &roots[2].ID,
		OwnerMemberID: &otherMem.ID,
		Title:         "Other Private Child",
		CreatedBy:     other.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage otherChild: %v", err)
	}

	// Workspace creation seeds 2 starter roots + 4 created roots = 6 roots total.
	// Page through all roots with limit=2 and collect HasChildren flags.
	var allRoots []store.Page
	hasChildrenByID := map[string]bool{}
	offset := 0
	for pageNum := 0; ; pageNum++ {
		res, err := st.ListSidebarChildPages(ctx, ws.ID, owner.ID, nil, 2, offset)
		if err != nil {
			t.Fatalf("ListSidebarChildPages page %d: %v", pageNum, err)
		}
		if len(res.Pages) != 2 {
			t.Fatalf("page %d: expected 2 items, got %d", pageNum, len(res.Pages))
		}
		allRoots = append(allRoots, res.Pages...)
		for k, v := range res.HasChildren {
			if v {
				hasChildrenByID[k] = true
			}
		}
		if pageNum < 2 {
			if !res.HasMore || res.NextOffset != (pageNum+1)*2 {
				t.Fatalf("page %d: expected HasMore=true NextOffset=%d, got hasMore=%v next=%d", pageNum, (pageNum+1)*2, res.HasMore, res.NextOffset)
			}
			offset = res.NextOffset
		} else {
			if res.HasMore || res.NextOffset != 0 {
				t.Fatalf("last page: expected HasMore=false NextOffset=0, got hasMore=%v next=%d", res.HasMore, res.NextOffset)
			}
			break
		}
	}
	if len(allRoots) != 6 {
		t.Fatalf("expected 6 paginated roots total, got %d", len(allRoots))
	}
	if !hasChildrenByID[roots[0].ID] {
		t.Fatalf("expected Root 0 HasChildren=true")
	}
	if hasChildrenByID[roots[1].ID] {
		t.Fatalf("expected Root 1 HasChildren=false (deleted/row children ignored)")
	}
	if hasChildrenByID[roots[2].ID] {
		t.Fatalf("expected Root 2 HasChildren=false for owner (private child belongs to other)")
	}

	page2Other, err := st.ListSidebarChildPages(ctx, ws.ID, other.ID, nil, 10, 0)
	if err != nil {
		t.Fatalf("ListSidebarChildPages page2Other: %v", err)
	}
	if !page2Other.HasChildren[roots[2].ID] {
		t.Fatalf("expected Root 2 HasChildren=true for other member")
	}

	childrenOf0, err := st.ListSidebarChildPages(ctx, ws.ID, owner.ID, &roots[0].ID, 10, 0)
	if err != nil {
		t.Fatalf("ListSidebarChildPages root 0 children: %v", err)
	}
	if len(childrenOf0.Pages) != 1 || childrenOf0.Pages[0].Title != "Root 0 Live Child" || childrenOf0.HasMore {
		t.Fatalf("unexpected root 0 children: %+v", childrenOf0)
	}
}

func TestResolveWorkspaceBundleTruncationAndWindow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	owner, err := st.CreateUser(ctx, "large-owner@example.com", "Large Owner", "hash", true)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "large-ws", "Large WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// Below inline limit: SidebarTruncated must be false.
	firstRoot, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Branch A",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage Branch A: %v", err)
	}
	branchB, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Branch B",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage Branch B: %v", err)
	}
	branchBChild, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &branchB.ID,
		Title:        "Branch B Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage Branch B Child: %v", err)
	}
	branchBGrandchild, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &branchBChild.ID,
		Title:        "Branch B Grandchild",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage Branch B Grandchild: %v", err)
	}

	smallBundle, err := st.ResolveWorkspaceBundle(ctx, owner.ID, ws.Slug)
	if err != nil {
		t.Fatalf("ResolveWorkspaceBundle small: %v", err)
	}
	if smallBundle.SidebarTruncated {
		t.Fatalf("expected SidebarTruncated=false below limit, got true (pages=%d)", len(smallBundle.SidebarPages))
	}

	// Create enough nested pages under Branch A to exceed DefaultSidebarInlineLimit (200).
	// Put 225 children under Branch A so roots stay small while total live pages = 229 > 200.
	var branchASiblingUnderChild store.Page
	branchAChild, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &firstRoot.ID,
		Title:        "Branch A Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage Branch A Child: %v", err)
	}
	for i := 0; i < 224; i++ {
		pg, err := st.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  ws.ID,
			ParentPageID: &branchAChild.ID,
			Title:        fmt.Sprintf("A-Leaf %03d", i),
			CreatedBy:    owner.ID,
		})
		if err != nil {
			t.Fatalf("CreatePage A-Leaf %d: %v", i, err)
		}
		if i == 0 {
			branchASiblingUnderChild = pg
		}
	}

	largeBundle, err := st.ResolveWorkspaceBundle(ctx, owner.ID, ws.Slug)
	if err != nil {
		t.Fatalf("ResolveWorkspaceBundle large: %v", err)
	}
	if !largeBundle.SidebarTruncated {
		t.Fatalf("expected SidebarTruncated=true above %d pages", store.DefaultSidebarInlineLimit)
	}
	if len(largeBundle.SidebarPages) != store.DefaultSidebarInlineLimit {
		t.Fatalf("expected ResolveWorkspaceBundle capped at %d pages, got %d", store.DefaultSidebarInlineLimit, len(largeBundle.SidebarPages))
	}

	// Window around Branch B Grandchild must include roots (Branch A, Branch B), Branch B Child & Grandchild,
	// HasChildren[Branch A]=true (collapsed), and MUST NOT load Branch A's 224 deep leaves!
	win, err := st.ListSidebarWindow(ctx, ws.ID, owner.ID, branchBGrandchild.ID, store.DefaultSidebarWindowPerParent)
	if err != nil {
		t.Fatalf("ListSidebarWindow: %v", err)
	}
	if !win.HasChildren[firstRoot.ID] {
		t.Fatalf("expected collapsed Branch A to report HasChildren=true")
	}
	byID := make(map[string]store.Page, len(win.Pages))
	for _, p := range win.Pages {
		byID[p.ID] = p
	}
	for _, wantID := range []string{firstRoot.ID, branchB.ID, branchBChild.ID, branchBGrandchild.ID} {
		if _, ok := byID[wantID]; !ok {
			t.Fatalf("expected page %s in sidebar window", wantID)
		}
	}
	if _, ok := byID[branchAChild.ID]; ok {
		t.Fatalf("did not expect unrelated collapsed Branch A child %s in window", branchAChild.ID)
	}
	if _, ok := byID[branchASiblingUnderChild.ID]; ok {
		t.Fatalf("did not expect deep Branch A leaf %s in window", branchASiblingUnderChild.ID)
	}
}

func TestListSidebarWindowActiveBranchPaginationAndCounts(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	owner, err := st.CreateUser(ctx, "psalms@example.com", "Psalms Owner", "hash", true)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "psalms-ws", "Psalms WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	psalmsBook, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Psalms",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage Psalms: %v", err)
	}
	otherBook, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Proverbs",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage Proverbs: %v", err)
	}
	for i := 1; i <= 3; i++ {
		if _, err := st.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  ws.ID,
			ParentPageID: &otherBook.ID,
			Title:        fmt.Sprintf("Proverbs %d", i),
			CreatedBy:    owner.ID,
		}); err != nil {
			t.Fatalf("CreatePage Proverbs %d: %v", i, err)
		}
	}

	var psalm150 store.Page
	for i := 1; i <= 150; i++ {
		pg, err := st.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:  ws.ID,
			ParentPageID: &psalmsBook.ID,
			Title:        fmt.Sprintf("Psalm %03d", i),
			CreatedBy:    owner.ID,
		})
		if err != nil {
			t.Fatalf("CreatePage Psalm %d: %v", i, err)
		}
		if i == 150 {
			psalm150 = pg
		}
	}

	// Opening the parent Psalms book caps its first window at 100 children with HasMoreByParent=true.
	winParent, err := st.ListSidebarWindow(ctx, ws.ID, owner.ID, psalmsBook.ID, store.DefaultSidebarWindowPerParent)
	if err != nil {
		t.Fatalf("ListSidebarWindow parent: %v", err)
	}
	if winParent.ChildCounts[psalmsBook.ID] != 150 {
		t.Fatalf("expected Psalms direct child count 150, got %d", winParent.ChildCounts[psalmsBook.ID])
	}
	if winParent.ChildCounts[otherBook.ID] != 3 {
		t.Fatalf("expected Proverbs direct child count 3, got %d", winParent.ChildCounts[otherBook.ID])
	}
	if !winParent.HasMoreByParent[psalmsBook.ID] {
		t.Fatalf("expected HasMoreByParent[psalmsBook]=true when 150 children exceed window of 100")
	}
	if winParent.NextOffsetByParent[psalmsBook.ID] != 100 {
		t.Fatalf("expected NextOffsetByParent[psalmsBook]=100, got %d", winParent.NextOffsetByParent[psalmsBook.ID])
	}

	// Opening Psalm 150 (past offset 100) auto-pages through it so all 150 children load with no lingering Load more.
	winLeaf, err := st.ListSidebarWindow(ctx, ws.ID, owner.ID, psalm150.ID, store.DefaultSidebarWindowPerParent)
	if err != nil {
		t.Fatalf("ListSidebarWindow leaf 150: %v", err)
	}
	if winLeaf.ChildCounts[psalmsBook.ID] != 150 {
		t.Fatalf("expected leaf window Psalms count 150, got %d", winLeaf.ChildCounts[psalmsBook.ID])
	}
	if winLeaf.HasMoreByParent[psalmsBook.ID] {
		t.Fatalf("did not expect HasMoreByParent[psalmsBook]=true once Psalm 150 auto-paged all 150 children")
	}
	psalmCount := 0
	for _, pg := range winLeaf.Pages {
		if pg.ParentPageID != nil && *pg.ParentPageID == psalmsBook.ID {
			psalmCount++
		}
	}
	if psalmCount != 150 {
		t.Fatalf("expected all 150 Psalms in leaf window, got %d", psalmCount)
	}
}
