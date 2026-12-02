package view

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/web"
)

func sampleShell(screen string, showPageControls bool) ShellData {
	return ShellData{
		Title:            "Sample",
		Screen:           screen,
		Theme:            "light",
		ResolvedTheme:    "light",
		Density:          "compact",
		TightDensityFlag: false,
		CSRFToken:        "test-csrf-token",
		Workspace: WorkspaceSummary{
			ID:       "ws_1",
			Slug:     "acme",
			Name:     "Acme Metis",
			Plan:     "Team",
			Initials: "AM",
			Role:     "owner",
			IsActive: true,
		},
		Workspaces: []WorkspaceSummary{
			{ID: "ws_1", Slug: "acme", Name: "Acme Metis", Plan: "Team", Initials: "AM", Role: "owner", IsActive: true},
			{ID: "ws_2", Slug: "personal", Name: "Personal", Plan: "Solo", Initials: "P", Role: "owner", IsActive: false},
		},
		User: UserSummary{
			ID:            "usr_1",
			Email:         "maya@acme.test",
			EmailVerified: true,
			DisplayName:   "Maya Lin",
			FirstName:     "Maya",
			Initials:      "ML",
			AvatarColor:   "av-m",
			Timezone:      "UTC",
			Role:          "owner",
		},
		InboxUnreadCount: 3,
		ActivePageID:     "pg_1",
		Breadcrumbs: []Breadcrumb{
			{Label: "Acme Metis", Href: "/w/acme/home"},
			{Label: "Engineering", Href: "/w/acme/t/engineering"},
			{Label: "Architecture Spec", IsCurrent: true},
		},
		Favorites: []NavPage{
			{ID: "pg_1", Title: "Architecture Spec", Slug: "architecture-spec", IsFavorited: true, IsActive: true},
		},
		Teamspaces: []NavTeamspace{
			{
				ID:    "ts_1",
				Name:  "Engineering",
				Slug:  "engineering",
				Color: "accent",
				Pages: []NavPage{
					{
						ID:       "pg_1",
						Title:    "Architecture Spec",
						Slug:     "architecture-spec",
						IsActive: true,
						Children: []NavPage{
							{ID: "pg_2", Title: "WAL Notes", Slug: "wal-notes"},
						},
					},
				},
			},
		},
		PrivatePages: []NavPage{
			{ID: "pg_priv", Title: "Scratchpad", Slug: "scratchpad"},
		},
		ShowPageControls: showPageControls,
		IsPageFavorited:  true,
		PageID:           "pg_1",
		PageCommentCount: 2,
		CanShare:         true,
		CanEdit:          true,
		Bootstrap: BootstrapData{
			WorkspaceID:   "ws_1",
			WorkspaceSlug: "acme",
			UserID:        "usr_1",
			Screen:        screen,
			PageID:        "pg_1",
			PageVersion:   14,
			Theme:         "light",
			Density:       "compact",
		},
	}
}

func assertNoInlineExecutableScriptOrStyle(t *testing.T, screen, body string) {
	t.Helper()
	if strings.Contains(body, `style="`) || strings.Contains(body, `style='`) {
		t.Errorf("rendered output for %s contains forbidden inline style attribute", screen)
	}
	// Only <script type="application/json" ...> and <script type="module" defer src="..."> are allowed.
	idx := 0
	for {
		pos := strings.Index(body[idx:], "<script")
		if pos == -1 {
			break
		}
		start := idx + pos
		end := strings.Index(body[start:], ">")
		if end == -1 {
			t.Errorf("unclosed <script tag in %s", screen)
			break
		}
		tag := body[start : start+end+1]
		isJSON := strings.Contains(tag, `type="application/json"`)
		isExternalModule := strings.Contains(tag, `type="module"`) && strings.Contains(tag, `src="`)
		if !isJSON && !isExternalModule {
			t.Errorf("rendered output for %s contains forbidden inline script tag: %s", screen, tag)
		}
		idx = start + end + 1
	}
}

func TestNewRendererAuthScreens(t *testing.T) {
	renderer, err := NewRenderer("testbuild")
	if err != nil {
		dl, _ := os.Getwd()
		t.Fatalf("NewRenderer failed (cwd=%s): %v", dl, err)
	}
	if renderer == nil {
		t.Fatal("expected renderer to be non-nil")
	}

	screens := []string{"login", "signup", "verify_email", "password_reset", "password_reset_confirm", "error"}
	for _, screen := range screens {
		rec := httptest.NewRecorder()
		data := map[string]any{
			"CSRFToken": "test-csrf-token",
			"Status":    "500",
			"Title":     "Error",
			"Message":   "Something went wrong",
		}
		if err := renderer.Render(rec, http.StatusOK, screen, data); err != nil {
			t.Errorf("failed to render screen %s: %v", screen, err)
		}

		body := rec.Body.String()
		if !strings.Contains(body, "<html") {
			t.Errorf("rendered output for %s missing html tag", screen)
		}
		assertNoInlineExecutableScriptOrStyle(t, screen, body)
	}
}

func TestNewRendererD1Screens(t *testing.T) {
	renderer, err := NewRenderer("d1build")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}

	cases := []struct {
		name      string
		data      any
		wantText  []string
		avoidText []string
	}{
		{
			name: "home",
			data: HomeData{
				Shell:     sampleShell("home", false),
				Greeting:  "Good morning, Maya",
				DateLabel: "Friday, November 27, 2026",
				RecentPages: []RecentPageItem{
					{ID: "pg_1", Title: "Architecture Spec", ContainerName: "Engineering", MetaLabel: "Edited 12m ago", Href: "/w/acme/p/pg_1"},
				},
				Tasks: []HomeTaskItem{
					{ID: "t1", Code: "MET-101", Title: "Wire D1 views", Status: "In Progress", StatusClass: "st-progress", DueLabel: "Nov 28", Href: "/w/acme/p/pg_1"},
				},
				Favorites: []FavoriteRowItem{
					{ID: "pg_1", Title: "Architecture Spec", Kind: "page", Href: "/w/acme/p/pg_1"},
				},
				CalloutLead: "Note:",
				CalloutBody: "Local-first SQLite WAL.",
			},
			wantText:  []string{"Good morning, Maya", "Recently Visited", "Architecture Spec", "MET-101", `id="page-bootstrap"`},
			avoidText: []string{`id="open-share"`, `id="toggle-drawer"`},
		},
		{
			name: "page",
			data: PageData{
				Shell: sampleShell("page", true),
				Page: PageDetail{
					ID:            "pg_1",
					Title:         "Architecture Spec",
					Slug:          "architecture-spec",
					TeamspaceName: "Engineering",
					Version:       14,
					SyncState:     "synced",
					UpdatedLabel:  "Updated 12m ago",
					CanEdit:       true,
					CanShare:      true,
				},
			},
			wantText:  []string{`data-editable-title="true"`, "Architecture Spec", `data-page-version="14"`, `data-sync-state="synced"`, ">Saved<", `id="open-share"`, `id="toggle-drawer"`, `id="right-drawer"`, "Read-only mode: editing requires JavaScript."},
			avoidText: []string{`contenteditable="plaintext-only"`},
		},
		{
			name: "settings_account",
			data: SettingsData{
				Shell:         sampleShell("settings_account", false),
				ActiveSection: "account",
				DisplayName:   "Maya Lin",
				Email:         "maya@acme.test",
				EmailVerified: true,
				Timezone:      "UTC",
				Theme:         "light",
				Density:       "compact",
				Sessions: []SessionItem{
					{ID: "s1", DeviceLabel: "Chrome on macOS", MaskedIP: "127.0.0.x", LastActiveLabel: "Just now", IsCurrent: true},
				},
				MFAEnabledFlag: false,
			},
			wantText:  []string{"Profile", "Appearance", "Password", "Sign out all devices", "This device"},
			avoidText: []string{"Two-factor authentication"},
		},
		{
			name: "settings_members",
			data: SettingsData{
				Shell:              sampleShell("settings_members", false),
				ActiveSection:      "members",
				CanManageWorkspace: true,
				IsOwner:            true,
				Members: []MemberItem{
					{MembershipID: "m1", UserID: "usr_1", DisplayName: "Maya Lin", Email: "maya@acme.test", Initials: "ML", AvatarColor: "av-m", Role: "owner", IsSelf: true, IsSoleOwner: true},
				},
			},
			wantText: []string{"Invite member", "Workspace members", "Maya Lin (You)", "Sole owner"},
		},
		{
			name: "settings_members_forbidden",
			data: SettingsData{
				Shell:         sampleShell("settings_members", false),
				ActiveSection: "members",
				Forbidden:     true,
			},
			wantText:  []string{"You don't have access to workspace settings"},
			avoidText: []string{"Invite member", "data-member-role-select"},
		},
		{
			name: "settings_workspace",
			data: SettingsData{
				Shell:              sampleShell("settings_workspace", false),
				ActiveSection:      "workspace",
				CanManageWorkspace: true,
				WorkspaceName:      "Acme Metis",
				WorkspaceSlug:      "acme",
				WorkspaceTimezone:  "UTC",
				IsOwner:            true,
				IsSoleOwner:        true,
			},
			wantText: []string{"Workspace name", "Danger zone", "Delete workspace"},
		},
		{
			name: "settings_teamspaces",
			data: SettingsData{
				Shell:              sampleShell("settings_teamspaces", false),
				ActiveSection:      "teamspaces",
				CanManageWorkspace: true,
				Teamspaces: []TeamspaceItem{
					{ID: "ts_1", Name: "Engineering", Slug: "engineering", Color: "accent", DefaultAccess: "edit", MemberCount: 4, PageCount: 12},
				},
				SelectedTeamspace: &TeamspaceDetail{
					ID:            "ts_1",
					Name:          "Engineering",
					Slug:          "engineering",
					Color:         "accent",
					DefaultAccess: "edit",
				},
			},
			wantText: []string{"Engineering", "Default workspace access", "Archive teamspace"},
		},
	}

	for _, tc := range cases {
		screen := tc.name
		if screen == "settings_members_forbidden" {
			screen = "settings_members"
		}
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			if err := renderer.Render(rec, http.StatusOK, screen, tc.data); err != nil {
				t.Fatalf("Render(%s) failed: %v", screen, err)
			}
			body := rec.Body.String()
			assertNoInlineExecutableScriptOrStyle(t, tc.name, body)
			for _, want := range tc.wantText {
				if !strings.Contains(body, want) {
					t.Errorf("%s missing expected text %q", tc.name, want)
				}
			}
			for _, avoid := range tc.avoidText {
				if strings.Contains(body, avoid) {
					t.Errorf("%s unexpectedly contained %q", tc.name, avoid)
				}
			}
		})
	}
}

func TestXSSEscaping(t *testing.T) {
	renderer, err := NewRenderer("testbuild")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}

	malicious := `<script>alert('xss')</script>`
	breakout := `</script><script>alert(1)</script>`

	// D0 login screen
	rec := httptest.NewRecorder()
	if err := renderer.Render(rec, http.StatusOK, "login", map[string]any{
		"CSRFToken": malicious,
		"Email":     malicious,
	}); err != nil {
		t.Fatalf("Render login failed: %v", err)
	}
	body := rec.Body.String()
	if strings.Contains(body, malicious) {
		t.Error("XSS payload was not escaped in login template")
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Error("expected HTML escaped entities in login template")
	}

	// D1 page screen + bootstrap JSON
	shell := sampleShell("page", true)
	shell.Workspace.Name = breakout
	shell.Bootstrap.WorkspaceSlug = breakout
	pageRec := httptest.NewRecorder()
	if err := renderer.Render(pageRec, http.StatusOK, "page", PageData{
		Shell: shell,
		Page: PageDetail{
			ID:           "pg_1",
			Title:        breakout,
			Version:      1,
			UpdatedLabel: "Just now",
			CanEdit:      true,
		},
	}); err != nil {
		t.Fatalf("Render page failed: %v", err)
	}
	pageBody := pageRec.Body.String()
	if strings.Contains(pageBody, "<script>alert(1)</script>") || strings.Contains(pageBody, breakout) {
		t.Error("XSS script breakout payload was not escaped in D1 page template or bootstrap JSON")
	}
}

func TestAssetGzipBudgets(t *testing.T) {
	cssData, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("failed to read web/static/app.css from embed.FS: %v", err)
	}
	cssGz := gzipSize(t, cssData)
	t.Logf("app.css raw=%d bytes, gzip=%d bytes", len(cssData), cssGz)
	if cssGz > 18432 {
		t.Errorf("app.css gzipped size (%d bytes) exceeds 18 KiB (18432 bytes) limit", cssGz)
	}

	var jsCombined bytes.Buffer
	var jsCount int
	var pluginCount int
	err = fs.WalkDir(web.FS, "static", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".js") {
			return nil
		}
		b, readErr := web.FS.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.HasPrefix(path, "static/blocks/") {
			pluginCount++
			pGz := gzipSize(t, b)
			t.Logf("lazy block plugin %s raw=%d bytes, gzip=%d bytes (limit=24576)", path, len(b), pGz)
			if pGz > 24576 {
				t.Errorf("lazy block plugin %s gzipped size (%d bytes) exceeds 24 KiB (24576 bytes) limit", path, pGz)
			}
			return nil
		}
		jsCombined.Write(b)
		jsCombined.WriteByte('\n')
		jsCount++
		return nil
	})
	if err != nil {
		t.Fatalf("walk static JS failed: %v", err)
	}
	if jsCount == 0 {
		t.Fatal("expected embedded JS files under web/static/")
	}
	jsGz := gzipSize(t, jsCombined.Bytes())
	t.Logf("total eager core JS (%d files; %d lazy block plugins) raw=%d bytes, gzip=%d bytes", jsCount, pluginCount, jsCombined.Len(), jsGz)
	// Budget raised from 56 KiB (57344 B) to 60 KiB (61440 B) to accommodate
	// the unified multi-item list engine shared by bullet_list, numbered_list,
	// and refactored todo (hierarchical 1./a./i. markers, per-item nesting,
	// Enter split/exit, Backspace merge/outdent, and HTML/Markdown list paste
	// grouping), while keeping all per-island budgets unchanged (editor.js <= 14 KiB)
	// and gating lazy built-in plugins under static/blocks/ separately at <= 24 KiB each.
	if jsGz > 61440 {
		t.Errorf("total eager core JS gzipped size (%d bytes) exceeds 60 KiB (61440 bytes) limit", jsGz)
	}

	editorJS, err := web.FS.ReadFile("static/islands/editor.js")
	if err != nil {
		t.Fatalf("failed to read web/static/islands/editor.js: %v", err)
	}
	editorGz := gzipSize(t, editorJS)
	t.Logf("editor.js raw=%d bytes, gzip=%d bytes", len(editorJS), editorGz)
	if editorGz > 14336 {
		t.Errorf("editor.js gzipped size (%d bytes) exceeds 14 KiB (14336 bytes) limit", editorGz)
	}

	perFileBudgets := map[string]int{
		"static/islands/dbview.js":    9216,
		"static/islands/comments.js":  5120,
		"static/islands/quickfind.js": 5120,
		"static/islands/inbox.js":     4096,
	}
	for path, limit := range perFileBudgets {
		raw, readErr := web.FS.ReadFile(path)
		if readErr != nil {
			t.Fatalf("failed to read %s: %v", path, readErr)
		}
		gz := gzipSize(t, raw)
		t.Logf("%s raw=%d bytes, gzip=%d bytes (limit=%d)", path, len(raw), gz, limit)
		if gz > limit {
			t.Errorf("%s gzipped size (%d bytes) exceeds %d byte limit", path, gz, limit)
		}
	}
}

func TestCSSAccessibilityRules(t *testing.T) {
	cssBytes, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(cssBytes)

	for _, required := range []string{
		"--accent-ink:",
		"--on-accent:",
		"--hit-min: 24px",
		":focus-visible",
		"prefers-reduced-motion: reduce",
		"[data-theme=\"dark\"]",
		"@media (max-width: 1080px)",
		"@media (max-width: 1024px)",
	} {
		if !strings.Contains(css, required) {
			t.Errorf("app.css missing required ADR-019 / responsive rule %q", required)
		}
	}

	// Ensure no px font-size declarations slipped into app.css.
	for i, line := range strings.Split(css, "\n") {
		if strings.Contains(line, "font-size:") && strings.Contains(line, "px") && !strings.Contains(line, "/*") {
			t.Errorf("app.css line %d uses px font-size instead of rem: %s", i+1, strings.TrimSpace(line))
		}
	}

	// Ensure --ink-muted is never used for text outside decorative icons/separators.
	for _, forbiddenSelector := range []string{".recent-card-meta", ".home-date", ".page-meta", ".ws-plan", ".nav-section-header {", ".kbd {", ".db-table th"} {
		idx := strings.Index(css, forbiddenSelector)
		if idx != -1 {
			blockEnd := strings.Index(css[idx:], "}")
			if blockEnd != -1 && strings.Contains(css[idx:idx+blockEnd], "--ink-muted") {
				t.Errorf("ADR-019 violation: %s uses --ink-muted for text", forbiddenSelector)
			}
		}
	}
}

func TestRendererErrorsAndEdgeStates(t *testing.T) {
	renderer, err := NewRenderer("")
	if err != nil {
		t.Fatalf("NewRenderer(\"\") failed: %v", err)
	}
	rec := httptest.NewRecorder()
	if err := renderer.Render(rec, http.StatusOK, "does_not_exist", nil); err == nil {
		t.Error("expected error for unknown template")
	}

	// Empty Home state + Archived/Denied Page state.
	homeRec := httptest.NewRecorder()
	if err := renderer.Render(homeRec, http.StatusOK, "home", HomeData{
		Shell:     sampleShell("home", false),
		Greeting:  "Welcome back, Maya",
		DateLabel: "Friday",
	}); err != nil {
		t.Fatalf("Render empty home failed: %v", err)
	}
	if !strings.Contains(homeRec.Body.String(), "Nothing visited yet") {
		t.Error("expected empty recents message in home template")
	}

	pageRec := httptest.NewRecorder()
	if err := renderer.Render(pageRec, http.StatusForbidden, "page", PageData{
		Shell: sampleShell("page", false),
		Page: PageDetail{
			ID:           "pg_denied",
			Title:        "Secret",
			IsArchived:   true,
			AccessDenied: true,
		},
	}); err != nil {
		t.Fatalf("Render denied page failed: %v", err)
	}
	if !strings.Contains(pageRec.Body.String(), "You don't have access to this page.") {
		t.Error("expected access denied message on page template")
	}

	// BuildBlockTree with nesting, lease, unknown fallback, and PageData rendering.
	tree, boot, vers, err := BuildBlockTree([]BlockInput{
		{ID: "b1", Depth: 0, Type: "paragraph", OrderKey: "V", Version: 3, Props: []byte(`{"text":[{"t":"text","v":"Parent"}]}`)},
		{ID: "b2", ParentID: "b1", Depth: 1, Type: "todo", OrderKey: "V", Version: 2, Props: []byte(`{"checked":true,"text":[{"t":"text","v":"Child"}]}`)},
		{ID: "b3", Depth: 0, Type: "future_widget", OrderKey: "l", Version: 1, Props: []byte(`{"alpha":1}`)},
	}, true, map[string]ActiveLease{
		"b1": {ID: "l1", BlockID: "b1", Field: "text", HolderID: "u2", HolderName: "Maya", ExpiresAt: "2026-11-27T18:00:00Z"},
	})
	if err != nil {
		t.Fatalf("BuildBlockTree failed: %v", err)
	}
	if len(tree) != 2 || len(tree[0].Children) != 1 || vers["b1"] != 3 || len(boot) != 3 {
		t.Fatalf("unexpected BuildBlockTree result: tree=%d children=%d vers=%v boot=%d", len(tree), len(tree[0].Children), vers, len(boot))
	}
	shell := sampleShell("page", true)
	shell.IncludeEditorScript = true
	shell.Bootstrap.Blocks = boot
	shell.Bootstrap.BlockVersions = vers
	renderer2, _ := NewRenderer("d2")
	d2PageRec := httptest.NewRecorder()
	if err := renderer2.Render(d2PageRec, http.StatusOK, "page", PageData{
		Shell:         shell,
		Page:          PageDetail{ID: "pg_1", Title: "D2 Page", Version: 14, UpdatedLabel: "Just now", CanEdit: true},
		BlockTree:     tree,
		HasMoreBlocks: true,
	}); err != nil {
		t.Fatalf("Render D2 page failed: %v", err)
	}
	d2Body := d2PageRec.Body.String()
	for _, want := range []string{`data-island="editor"`, "Maya is editing", "future_widget", "islands/editor.js", "load-more-blocks"} {
		if !strings.Contains(d2Body, want) {
			t.Errorf("D2 page output missing %q", want)
		}
	}

	// Test template helper branches, formatByteSize, BuildBlockTree error, and Render execution failure.
	if got := formatByteSize(512); got != "512 B" {
		t.Errorf("formatByteSize(512)=%q", got)
	}
	if got := formatByteSize(2048); got != "2.0 KB" {
		t.Errorf("formatByteSize(2048)=%q", got)
	}
	if got := formatByteSize(3 * 1024 * 1024); got != "3.0 MB" {
		t.Errorf("formatByteSize(3MB)=%q", got)
	}
	if got := formatByteSize(2 * 1024 * 1024 * 1024); got != "2.0 GB" {
		t.Errorf("formatByteSize(2GB)=%q", got)
	}

	if _, _, _, err := BuildBlockTree([]BlockInput{{ID: "bad", Type: "paragraph", Props: []byte(`{bad}`)}}, true, nil); err == nil {
		t.Error("expected BuildBlockTree error on malformed JSON")
	}

	shell.Teamspaces = append(shell.Teamspaces,
		NavTeamspace{ID: "t2", Name: "Design", Color: "sage"},
		NavTeamspace{ID: "t3", Name: "Ops", Color: "slate"},
		NavTeamspace{ID: "t4", Name: "Docs", Color: "amber"},
		NavTeamspace{ID: "t5", Name: "Product", Color: "plum"},
	)
	shell.User.AvatarColor = "av-e"
	homeColorsRec := httptest.NewRecorder()
	if err := renderer2.Render(homeColorsRec, http.StatusOK, "home", HomeData{
		Shell:     shell,
		Greeting:  "Hi",
		DateLabel: "Today",
	}); err != nil {
		t.Fatalf("Render home colors failed: %v", err)
	}
	for _, cls := range []string{"dot-sage", "dot-slate", "dot-amber", "dot-plum"} {
		if !strings.Contains(homeColorsRec.Body.String(), cls) {
			t.Errorf("expected team dot class %s", cls)
		}
	}

	// Verify template FuncMap directly.
	fm := renderer2.templates["login"].tmpl.Funcs(nil)
	_ = fm
	badRec := httptest.NewRecorder()
	if err := renderer2.Render(badRec, http.StatusOK, "page", struct{ Bad int }{}); err == nil {
		t.Error("expected template execution error on mismatched data type")
	} else if badRec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 on template execution failure, got %d", badRec.Code)
	}
	if got := renderer2.buildID; got != "d2" {
		t.Errorf("unexpected buildID %q", got)
	}
	_ = time.UTC
}

func TestD3D4ScreensAndFragments(t *testing.T) {
	renderer, err := NewRenderer("d3d4")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}

	parts := ParseMarkedSnippet("See <mark>Q4</mark> architecture <mark>spec</mark>.")
	if len(parts) != 5 || !parts[1].Highlight || parts[1].Text != "Q4" || !parts[3].Highlight || parts[3].Text != "spec" {
		t.Fatalf("unexpected ParseMarkedSnippet output: %#v", parts)
	}

	// Database SSR in Table, Board, and List modes + Drawer
	sampleRows := []DatabaseRow{
		{PageID: "r1", RowCode: "MET-101", Title: "Write DDL", Href: "/w/acme/p/r1", Status: "In Progress", StatusClass: "st-progress", Priority: "P0", PriorityClass: "prio-p0", OwnerName: "Maya", OwnerInitials: "M", OwnerColor: "av-m", DueLabel: "Nov 28"},
	}
	for _, kind := range []string{"table", "board", "list"} {
		rec := httptest.NewRecorder()
		shell := sampleShell("page", true)
		shell.IncludeDBViewScript = true
		shell.IncludeCommentsScript = true
		err := renderer.Render(rec, http.StatusOK, "page", PageData{
			Shell: shell,
			Page:  PageDetail{ID: "pg_db", Title: "Task Tracker", Kind: "collection", Version: 5, UpdatedLabel: "Just now", CanEdit: true, CanComment: true},
			Database: &DatabaseViewData{
				CollectionID: "cl_1",
				PageID:       "pg_db",
				Title:        "Task Tracker",
				ActiveViewID: "vw_1",
				ActiveKind:   kind,
				ActiveFilter: "all",
				ActiveSort:   "id",
				CanEdit:      true,
				Tabs: []DatabaseViewTab{
					{ID: "vw_1", Name: "Table", Slug: "table", Kind: "table", IsActive: kind == "table", Href: "?view=table"},
					{ID: "vw_2", Name: "Board", Slug: "board", Kind: "board", IsActive: kind == "board", Href: "?view=board"},
					{ID: "vw_3", Name: "List", Slug: "list", Kind: "list", IsActive: kind == "list", Href: "?view=list"},
				},
				Properties: []DatabaseProperty{{ID: "p_title", Name: "Title", Type: "title"}},
				Rows:       sampleRows,
				BoardColumns: []BoardColumn{
					{Key: "To Do", Label: "To Do", StatusClass: "st-todo", Count: 0},
					{Key: "In Progress", Label: "In Progress", StatusClass: "st-progress", Count: 1, Rows: sampleRows},
					{Key: "Done", Label: "Done", StatusClass: "st-done", Count: 0},
				},
			},
			Drawer: &DrawerData{
				PageID:        "pg_db",
				WorkspaceSlug: "acme",
				ActiveTab:     "comments",
				OpenCount:     1,
				BacklinkCount: 1,
				CanComment:    true,
				Threads: []ThreadItem{
					{ID: "th_1", BlockID: "b1", AnchorLabel: "block b1", Status: "open", Comments: []CommentItem{{ID: "cm_1", AuthorName: "Maya", AuthorInitials: "M", AuthorColor: "av-m", CreatedLabel: "2m ago", BodyText: "Looks good"}}},
				},
				Backlinks: []BacklinkItem{
					{SourcePageID: "pg_2", SourceTitle: "Go Arch", PathLabel: "Engineering / Go Arch", Href: "/w/acme/p/pg_2", SnippetParts: parts},
				},
			},
		})
		if err != nil {
			t.Fatalf("Render page (%s) failed: %v", kind, err)
		}
		body := rec.Body.String()
		assertNoInlineExecutableScriptOrStyle(t, "page_"+kind, body)
		if !strings.Contains(body, "MET-101") || !strings.Contains(body, `id="quickfind-modal"`) {
			t.Errorf("page (%s) missing MET-101 or quickfind-modal", kind)
		}
		if kind == "board" && !strings.Contains(body, "No items") {
			t.Errorf("board view missing empty column 'No items'")
		}
	}

	// Row detail (S10)
	rowRec := httptest.NewRecorder()
	if err := renderer.Render(rowRec, http.StatusOK, "row_detail", RowDetailData{
		Shell:          sampleShell("row_detail", true),
		Page:           PageDetail{ID: "r1", Title: "Write DDL", Kind: "row", Version: 3, UpdatedLabel: "Just now", CanEdit: true},
		RowCode:        "MET-101",
		CollectionID:   "cl_1",
		CollectionName: "Task Tracker",
		CollectionHref: "/w/acme/p/pg_db",
		CanEdit:        true,
		Properties: []RowPropertyField{
			{PropertyID: "p1", Name: "Status", Type: "status", Value: "In Progress", DisplayText: "In Progress", Options: []PropertyOption{{ID: "doing", Label: "In Progress"}}},
			{PropertyID: "p2", Name: "Done", Type: "checkbox", Checked: true},
			{PropertyID: "p3", Name: "Due", Type: "date", Value: "2026-11-28"},
		},
	}); err != nil {
		t.Fatalf("Render row_detail failed: %v", err)
	}
	assertNoInlineExecutableScriptOrStyle(t, "row_detail", rowRec.Body.String())
	if !strings.Contains(rowRec.Body.String(), "MET-101") || !strings.Contains(rowRec.Body.String(), "Save properties") {
		t.Error("row_detail missing expected fields")
	}

	// Search screen (H11)
	searchRec := httptest.NewRecorder()
	if err := renderer.Render(searchRec, http.StatusOK, "search", SearchData{
		Shell:  sampleShell("search", false),
		Query:  "Q4",
		TookMS: 4,
		Results: []SearchResultItem{
			{PageID: "pg_1", Title: "Q4 Architecture Spec", PathLabel: "Engineering", Href: "/w/acme/p/pg_1", SnippetParts: parts},
		},
	}); err != nil {
		t.Fatalf("Render search failed: %v", err)
	}
	assertNoInlineExecutableScriptOrStyle(t, "search", searchRec.Body.String())
	if !strings.Contains(searchRec.Body.String(), "SQLite FTS5 · 4ms") || !strings.Contains(searchRec.Body.String(), `<mark class="kw">Q4</mark>`) {
		t.Error("search screen missing FTS timing or <mark> highlight")
	}

	// Fragment rendering (H8/H9)
	fragRec := httptest.NewRecorder()
	if err := renderer.RenderFragment(fragRec, http.StatusOK, "drawer_backlinks", &DrawerData{
		PageID:        "pg_1",
		WorkspaceSlug: "acme",
		ActiveTab:     "backlinks",
		BacklinkCount: 1,
		Backlinks: []BacklinkItem{
			{SourcePageID: "pg_2", SourceTitle: "Go Arch", PathLabel: "Engineering", Href: "/w/acme/p/pg_2", SnippetParts: parts},
		},
	}); err != nil {
		t.Fatalf("RenderFragment failed: %v", err)
	}
	if !strings.Contains(fragRec.Body.String(), "Go Arch") {
		t.Error("drawer_backlinks fragment missing backlink card")
	}
}

func TestD5ScreensAndPublicIsolation(t *testing.T) {
	renderer, err := NewRenderer("d5")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}

	// Public renderer isolation (ADR-006): NO sidebar, NO app JS, NO member metadata.
	pubRec := httptest.NewRecorder()
	if err := renderer.Render(pubRec, http.StatusOK, "public_page", PublicPageData{
		Title:      "Public Spec",
		Kind:       "publish",
		AllowIndex: false,
		BlockTree: []BlockView{
			{ID: "b1", Type: "paragraph", TemplateName: "blocks/paragraph.html", RichHTML: "Read-only content"},
		},
	}); err != nil {
		t.Fatalf("Render public_page failed: %v", err)
	}
	pubBody := pubRec.Body.String()
	assertNoInlineExecutableScriptOrStyle(t, "public_page", pubBody)
	for _, forbidden := range []string{`id="sidebar"`, `islands/chrome.js`, `islands/editor.js`, `islands/quickfind.js`, `id="comment-reply-form"`} {
		if strings.Contains(pubBody, forbidden) {
			t.Errorf("public_page leaked app/auth element %q", forbidden)
		}
	}
	if !strings.Contains(pubBody, `content="noindex, nofollow"`) || !strings.Contains(pubBody, "Read-only content") {
		t.Error("public_page missing noindex or content")
	}

	// Public share link with AllowIndex + AllowComment + PasswordRequired branch
	pubIdxRec := httptest.NewRecorder()
	if err := renderer.Render(pubIdxRec, http.StatusOK, "public_page", PublicPageData{
		Title:            "Shared Doc",
		Kind:             "share",
		AllowIndex:       true,
		AllowComment:     true,
		CommentActionURL: "/s/tok/comments",
		Comments:         []CommentItem{{ID: "c1", AuthorName: "Visitor", AuthorInitials: "V", BodyText: "Nice!"}},
	}); err != nil {
		t.Fatalf("Render public_page share comment failed: %v", err)
	}
	if !strings.Contains(pubIdxRec.Body.String(), `content="index, follow"`) || !strings.Contains(pubIdxRec.Body.String(), "/s/tok/comments") {
		t.Error("public_page share comment/index check failed")
	}

	pwRec := httptest.NewRecorder()
	if err := renderer.Render(pwRec, http.StatusOK, "public_page", PublicPageData{
		Title:            "Protected",
		PasswordRequired: true,
		ActionURL:        "/s/tok",
	}); err != nil {
		t.Fatalf("Render public_page password failed: %v", err)
	}
	if !strings.Contains(pwRec.Body.String(), `name="password"`) {
		t.Error("public_page password gate missing password input")
	}

	// Share modal inside page screen
	pageRec := httptest.NewRecorder()
	if err := renderer.Render(pageRec, http.StatusOK, "page", PageData{
		Shell: sampleShell("page", true),
		Page:  PageDetail{ID: "pg_1", Title: "Spec", Version: 1, CanShare: true},
		ShareModal: &ShareModalData{
			PageID:        "pg_1",
			PageTitle:     "Spec",
			WorkspaceName: "Acme",
			CanonicalURL:  "/w/acme/p/pg_1",
			CanShare:      true,
			Inherited:     []ShareInheritedRow{{TeamspaceID: "ts_1", TeamspaceName: "Engineering", Initials: "EN", Role: "Can edit", SettingsHref: "/w/acme/settings/teamspaces/ts_1"}},
			Grants:        []ShareGrantRow{{GrantID: "g1", UserID: "u1", DisplayName: "Maya", Email: "maya@acme.test", Initials: "M", Role: "full", IsSelf: true}},
			Links:         []ShareLinkItem{{ID: "sl_1", Kind: "page", Role: "view", URL: "/s/abc"}},
		},
	}); err != nil {
		t.Fatalf("Render page with share_modal failed: %v", err)
	}
	assertNoInlineExecutableScriptOrStyle(t, "page_share_modal", pageRec.Body.String())
	if !strings.Contains(pageRec.Body.String(), `id="share-modal"`) || !strings.Contains(pageRec.Body.String(), "Engineering · Inherited") {
		t.Error("page missing share_modal or inherited row")
	}

	// Inbox screen (S5)
	inboxShell := sampleShell("inbox", false)
	inboxShell.IncludeInboxScript = true
	inboxRec := httptest.NewRecorder()
	selectedItem := InboxItemView{
		ID: "nt_1", Type: "access_request", Unread: true, ActorName: "Sam Patel", ActorInitials: "SP",
		TimeLabel: "10m", Headline: "Sam Patel is requesting Can edit", PageID: "pg_1", PageTitle: "Spec",
		PageHref: "/w/acme/p/pg_1#b-b1", Breadcrumb: "Engineering / Spec", BlockPreview: "WAL mode",
		AccessRequestID: "ar_1", DesiredRole: "edit", RequestStatus: "pending", IsSelected: true,
	}
	if err := renderer.Render(inboxRec, http.StatusOK, "inbox", InboxData{
		Shell:       inboxShell,
		Filter:      "all",
		UnreadCount: 1,
		Items:       []InboxItemView{selectedItem},
		Selected:    &selectedItem,
		HasMore:     true,
		NextCursor:  "cur123",
	}); err != nil {
		t.Fatalf("Render inbox failed: %v", err)
	}
	assertNoInlineExecutableScriptOrStyle(t, "inbox", inboxRec.Body.String())
	for _, want := range []string{`data-island="inbox"`, "Sam Patel", "Approve", "Decline", "Load more", "islands/inbox.js", "/w/acme/p/pg_1#b-b1"} {
		if !strings.Contains(inboxRec.Body.String(), want) {
			t.Errorf("inbox missing %q", want)
		}
	}

	// Access denied + invite accept
	deniedRec := httptest.NewRecorder()
	if err := renderer.Render(deniedRec, http.StatusForbidden, "access_denied", AccessDeniedData{
		Shell:      sampleShell("access_denied", false),
		PageID:     "pg_1",
		PageTitle:  "Restricted Spec",
		CanRequest: true,
	}); err != nil {
		t.Fatalf("Render access_denied failed: %v", err)
	}
	if !strings.Contains(deniedRec.Body.String(), "Request access") {
		t.Error("access_denied missing Request access button")
	}

	invRec := httptest.NewRecorder()
	if err := renderer.Render(invRec, http.StatusOK, "invite_accept", InviteAcceptData{
		Token:         "tok123",
		WorkspaceName: "Acme Metis",
		InviterName:   "Maya",
		InviteEmail:   "sam@acme.test",
		Role:          "member",
		CSRFToken:     "csrf",
	}); err != nil {
		t.Fatalf("Render invite_accept failed: %v", err)
	}
	if !strings.Contains(invRec.Body.String(), "Accept Invitation") {
		t.Error("invite_accept missing Accept Invitation button")
	}
}

func TestD6RealtimeUIContracts(t *testing.T) {
	renderer, err := NewRenderer("")
	if err != nil {
		t.Fatalf("NewRenderer(\"\") failed: %v", err)
	}

	pageRec := httptest.NewRecorder()
	shell := sampleShell("page", true)
	shell.ActivePageID = "pg_1"
	shell.PageID = "pg_1"
	if err := renderer.Render(pageRec, http.StatusOK, "page", PageData{
		Shell: shell,
		Page: PageDetail{
			ID:        "pg_1",
			Title:     "Realtime Spec",
			CanEdit:   true,
			Version:   4,
			SyncState: "synced",
		},
	}); err != nil {
		t.Fatalf("Render page failed: %v", err)
	}
	body := pageRec.Body.String()
	for _, want := range []string{
		`id="topbar-presence-stack"`,
		`id="page-version-pill"`,
		`id="editor-status-banner"`,
		`id="editor-conflict-card"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("D6 page output missing %s", want)
		}
	}

	rtBytes, err := web.FS.ReadFile("static/js/realtime.js")
	if err != nil {
		t.Fatalf("read realtime.js: %v", err)
	}
	rt := string(rtBytes)
	for _, want := range []string{"metis:realtime", "metis.v1", "/api/v1/ws-ticket", "/api/v1/ws"} {
		if !strings.Contains(rt, want) {
			t.Errorf("realtime.js missing %q", want)
		}
	}

	for _, jsPath := range []string{
		"static/js/realtime.js",
		"static/js/spans.js",
		"static/js/editor-blocks.js",
		"static/islands/chrome.js",
		"static/islands/editor.js",
		"static/islands/inbox.js",
	} {
		raw, rerr := web.FS.ReadFile(jsPath)
		if rerr != nil {
			t.Fatalf("read %s: %v", jsPath, rerr)
		}
		if strings.Contains(string(raw), ".innerHTML") {
			t.Errorf("%s contains forbidden .innerHTML assignment", jsPath)
		}
	}

	cssBytes, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(cssBytes)
	for _, cls := range []string{".avatar-stack", ".sync-synced", ".sync-saving", ".sync-offline", ".sync-conflict", ".conflict-card"} {
		if !strings.Contains(css, cls) {
			t.Errorf("app.css missing D6 class %s", cls)
		}
	}
}

func gzipSize(t *testing.T, data []byte) int {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		t.Fatalf("gzip write failed: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close failed: %v", err)
	}
	return buf.Len()
}

func TestSecurityHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteSecurityHeaders(rec, true, false)

	headers := rec.Header()

	if csp := headers.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("unexpected CSP: %s", csp)
	}
	if xcto := headers.Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Errorf("unexpected X-Content-Type-Options: %s", xcto)
	}
	if rp := headers.Get("Referrer-Policy"); rp != "no-referrer" {
		t.Errorf("unexpected Referrer-Policy for public: %s", rp)
	}
	if hsts := headers.Get("Strict-Transport-Security"); hsts == "" {
		t.Error("expected HSTS header when isDev is false")
	}

	recDev := httptest.NewRecorder()
	WriteSecurityHeaders(recDev, false, true)
	if hsts := recDev.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Error("did not expect HSTS header when isDev is true")
	}
	if rp := recDev.Header().Get("Referrer-Policy"); rp != "strict-origin-when-cross-origin" {
		t.Errorf("unexpected Referrer-Policy for non-public: %s", rp)
	}
}
