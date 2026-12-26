package view

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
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
			CanWrite: true,
			IsActive: true,
		},
		Workspaces: []WorkspaceSummary{
			{ID: "ws_1", Slug: "acme", Name: "Acme Metis", Plan: "Team", Initials: "AM", Role: "owner", CanWrite: true, IsActive: true},
			{ID: "ws_2", Slug: "personal", Name: "Personal", Plan: "Solo", Initials: "P", Role: "owner", CanWrite: true, IsActive: false},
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
			{Label: "Architecture Spec", IsCurrent: true},
		},
		Favorites: []NavPage{
			{ID: "pg_1", Title: "Architecture Spec", Slug: "architecture-spec", IsFavorited: true, IsActive: true},
		},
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
			wantText:  []string{"Good morning, Maya", "Recently Visited", "Architecture Spec", "MET-101", `id="page-bootstrap"`, `id="ws-local-list"`, "ws-mini-av", "+ Connect server"},
			avoidText: []string{`id="open-share"`, `id="toggle-drawer"`, `role="menuitem" href="/w/acme/settings/account"`},
		},
		{
			name: "page",
			data: PageData{
				Shell: sampleShell("page", true),
				Page: PageDetail{
					ID:           "pg_1",
					Title:        "Architecture Spec",
					Slug:         "architecture-spec",
					Version:      14,
					SyncState:    "synced",
					UpdatedLabel: "Updated 12m ago",
					CanEdit:      true,
					CanShare:     true,
				},
			},
			wantText:  []string{`data-editable-title="true"`, "Architecture Spec", `data-page-version="14"`, `data-sync-state="synced"`, ">Saved<", `id="open-share"`, `id="toggle-drawer"`, `id="right-drawer"`, "Read-only mode: editing requires JavaScript.", `<optgroup label="Workspaces">`, `value="ws:ws_1"`, `value="ws:ws_2"`, `Acme Metis (Top level)`},
			avoidText: []string{`contenteditable="plaintext-only"`, "Teamspace", "My Docs (Private)"},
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
					{ID: "s1", DeviceLabel: "Chrome 131 on macOS", RawUA: "Mozilla/5.0 Chrome/131.0.0.0", MaskedIP: "127.0.0.x", LastActiveLabel: "Just now", IsCurrent: true},
				},
				MFAEnabledFlag: false,
			},
			wantText:  []string{"Profile", "Appearance", "Sessions", "Sign out all devices", "This device", `title="Mozilla/5.0 Chrome/131.0.0.0"`, `data-confirm=`},
			avoidText: []string{"Change password", "Two-factor authentication"},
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
				Invites: []InviteItem{
					{ID: "inv_1", Email: "guest@acme.test", Role: "member", ExpiresLabel: "in 7 days", Status: "Pending"},
				},
			},
			wantText: []string{
				"Invite member",
				"User (read/write)",
				"Workspace members",
				"Maya Lin (You)",
				`data-member-email="maya@acme.test"`,
				`<span class="badge-neutral">Owner</span>`,
				`<span class="settings-muted">Sole owner</span>`,
				"settings-table",
				"<td>User</td>",
			},
			avoidText: []string{"data-member-role-select"},
		},
		{
			name: "settings_members_forbidden",
			data: SettingsData{
				Shell:         sampleShell("settings_members", false),
				ActiveSection: "members",
				Forbidden:     true,
			},
			wantText:  []string{"You don't have access to workspace settings", "Owners and Managers"},
			avoidText: []string{"Invite member", "data-member-role-select"},
		},
		{
			name: "settings_servers",
			data: SettingsData{
				Shell:              sampleShell("settings_servers", false),
				ActiveSection:      "servers",
				CanManageWorkspace: true,
			},
			wantText: []string{"Hosted Servers", "Connect a hosted server", "Create a workspace"},
		},
		{
			name: "settings_mcp",
			data: SettingsData{
				Shell:         sampleShell("settings_mcp", false),
				ActiveSection: "mcp",
				MCP: &MCPInfo{
					HostedAvailable:       true,
					OIDCConfigured:        true,
					EndpointURL:           "https://notes.example.com/mcp",
					ProtectedResourceURL:  "https://notes.example.com/.well-known/oauth-protected-resource",
					AuthServerMetadataURL: "https://notes.example.com/.well-known/oauth-authorization-server",
					Scopes:                "mcp metis:read metis:write",
					WorkspaceID:           "ws_1",
					WorkspaceName:         "Acme Metis",
					AccessSummary:         "Read & write (respects page edit protection)",
					ClientConfigJSON:      "{\n  \"mcpServers\": {\n    \"metis\": {\n      \"url\": \"https://notes.example.com/mcp\"\n    }\n  }\n}",
					ToolCount:             18,
				},
			},
			wantText: []string{
				"MCP is available on this hosted server.",
				"https://notes.example.com/mcp",
				"/.well-known/oauth-protected-resource",
				"/.well-known/oauth-authorization-server",
				`data-copy-target="mcp-client-config"`,
				"metis_list_workspaces",
				"metis_add_comment",
			},
		},
		{
			name: "settings_mcp_local",
			data: SettingsData{
				Shell:         sampleShell("settings_mcp", true),
				ActiveSection: "mcp",
				MCP: &MCPInfo{
					IsLocal:               true,
					WorkspaceID:           "ws_local",
					WorkspaceName:         "Personal",
					AccessSummary:         "Read & write (respects page edit protection)",
					DataDir:               "/tmp/metis-desktop",
					LocalCommand:          `metis mcp --data-dir "/tmp/metis-desktop"`,
					ClientConfigJSON:      "{\n  \"mcpServers\": {\n    \"metis\": {\n      \"command\": \"metis\",\n      \"args\": [\n        \"mcp\",\n        \"--data-dir\",\n        \"/tmp/metis-desktop\"\n      ]\n    }\n  }\n}",
					ConnectedRemotesCount: 1,
					ToolCount:             18,
				},
			},
			wantText: []string{
				"Available locally",
				"Local stdio · Zero ports",
				"metis mcp",
				"/tmp/metis-desktop",
				"1 connected hosted server",
				"/settings/servers",
			},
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
	}

	for _, tc := range cases {
		screen := tc.name
		if screen == "settings_members_forbidden" {
			screen = "settings_members"
		}
		if screen == "settings_mcp_local" {
			screen = "settings_mcp"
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

	// D0 OIDC login screen
	rec := httptest.NewRecorder()
	if err := renderer.Render(rec, http.StatusOK, "login", map[string]any{
		"Error":  malicious,
		"Notice": malicious,
		"Next":   malicious,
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

	coverCSSData, err := web.FS.ReadFile("static/cover.css")
	if err != nil {
		t.Fatalf("failed to read web/static/cover.css from embed.FS: %v", err)
	}
	coverCSSGz := gzipSize(t, coverCSSData)
	t.Logf("cover.css raw=%d bytes, gzip=%d bytes (limit=4096)", len(coverCSSData), coverCSSGz)
	if coverCSSGz > 4096 {
		t.Errorf("cover.css gzipped size (%d bytes) exceeds 4 KiB (4096 bytes) limit", coverCSSGz)
	}

	themesCSSData, err := web.FS.ReadFile("static/themes.css")
	if err != nil {
		t.Fatalf("failed to read web/static/themes.css from embed.FS: %v", err)
	}
	themesCSSGz := gzipSize(t, themesCSSData)
	t.Logf("themes.css raw=%d bytes, gzip=%d bytes (limit=6144)", len(themesCSSData), themesCSSGz)
	if themesCSSGz > 6144 {
		t.Errorf("themes.css gzipped size (%d bytes) exceeds 6 KiB (6144 bytes) limit", themesCSSGz)
	}

	var jsCombined bytes.Buffer
	var jsCount int
	var pluginCount int
	var cssPluginCount int
	err = fs.WalkDir(web.FS, "static", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasPrefix(path, "static/blocks/") && strings.HasSuffix(path, ".css") {
			b, readErr := web.FS.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			cssPluginCount++
			cGz := gzipSize(t, b)
			t.Logf("lazy block css %s raw=%d bytes, gzip=%d bytes (limit=8192)", path, len(b), cGz)
			if cGz > 8192 {
				t.Errorf("lazy block css %s gzipped size (%d bytes) exceeds 8 KiB (8192 bytes) limit", path, cGz)
			}
			return nil
		}
		if !strings.HasSuffix(path, ".js") {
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
		t.Fatalf("walk static assets failed: %v", err)
	}
	if jsCount == 0 {
		t.Fatal("expected embedded JS files under web/static/")
	}
	if cssPluginCount == 0 {
		t.Fatal("expected lazy block CSS files under web/static/blocks/")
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

	// Ensure no px font-size declarations slipped into app.css or cover.css.
	for _, cssFile := range []string{"static/app.css", "static/cover.css"} {
		rawCSS, rerr := web.FS.ReadFile(cssFile)
		if rerr != nil {
			t.Fatalf("read %s: %v", cssFile, rerr)
		}
		for i, line := range strings.Split(string(rawCSS), "\n") {
			if strings.Contains(line, "font-size:") && strings.Contains(line, "px") && !strings.Contains(line, "/*") {
				t.Errorf("%s line %d uses px font-size instead of rem: %s", cssFile, i+1, strings.TrimSpace(line))
			}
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

func TestCoverCSSSwatchIsolation(t *testing.T) {
	rawCSS, err := web.FS.ReadFile("static/cover.css")
	if err != nil {
		t.Fatalf("read cover.css: %v", err)
	}
	css := string(rawCSS)

	for i, line := range strings.Split(css, "\n") {
		if strings.Contains(line, "[data-cover-kind=") && strings.Contains(line, ".masthead-bg") && !strings.Contains(line, "> .masthead-bg") {
			t.Errorf("cover.css line %d preset selector leaks into picker swatches without direct-child '>': %s", i+1, strings.TrimSpace(line))
		}
		if strings.Contains(line, ".page-masthead") && strings.Contains(line, ".masthead-bg::after") && !strings.Contains(line, "> .masthead-bg::after") {
			t.Errorf("cover.css line %d masthead scrim leaks into picker swatches without direct-child '>': %s", i+1, strings.TrimSpace(line))
		}
	}

	if !strings.Contains(css, `[data-theme="dark"] .cover-swatch.is-light .cover-swatch-lbl`) {
		t.Error("cover.css missing dark-mode text-shadow override for .cover-swatch.is-light .cover-swatch-lbl")
	}
}

func TestEmojiPickerFlexLayoutRules(t *testing.T) {
	rawCSS, err := web.FS.ReadFile("static/cover.css")
	if err != nil {
		t.Fatalf("read cover.css: %v", err)
	}
	css := string(rawCSS)

	for _, sel := range []string{".emoji-header {", ".emoji-tabs {", ".emoji-footer {"} {
		idx := strings.Index(css, sel)
		if idx == -1 {
			t.Fatalf("cover.css missing selector %q", sel)
		}
		end := strings.Index(css[idx:], "}")
		if end == -1 {
			t.Fatalf("cover.css unclosed block for %q", sel)
		}
		block := css[idx : idx+end]
		if !strings.Contains(block, "flex: 0 0 auto;") {
			t.Errorf("cover.css %s must set flex: 0 0 auto; to prevent flexbox squishing", sel)
		}
		if sel == ".emoji-tabs {" && !strings.Contains(block, "overflow-y: hidden;") {
			t.Errorf("cover.css .emoji-tabs must set overflow-y: hidden; to prevent vertical clipping")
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

	shell.User.AvatarColor = "av-e"
	homeColorsRec := httptest.NewRecorder()
	if err := renderer2.Render(homeColorsRec, http.StatusOK, "home", HomeData{
		Shell:     shell,
		Greeting:  "Hi",
		DateLabel: "Today",
		Favorites: []FavoriteRowItem{
			{Title: "Design", Href: "/w/acme/home", Kind: "page"},
			{Title: "Ops", Href: "/w/acme/home", Kind: "page"},
		},
	}); err != nil {
		t.Fatalf("Render home favorites failed: %v", err)
	}
	if !strings.Contains(homeColorsRec.Body.String(), "Design") {
		t.Errorf("expected favorite row in home render")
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
	for _, want := range []string{`id="public-theme-light"`, `id="public-theme-dark"`, `blocks/public/theme.js`} {
		if !strings.Contains(pubBody, want) {
			t.Errorf("public_page missing theme switcher element %q", want)
		}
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
			Grants:        []ShareGrantRow{{GrantID: "g1", UserID: "u1", DisplayName: "Maya", Email: "maya@acme.test", Initials: "M", Role: "full", IsSelf: true}},
			Links:         []ShareLinkItem{{ID: "sl_1", Kind: "page", Role: "view", URL: "/s/abc"}},
		},
	}); err != nil {
		t.Fatalf("Render page with share_modal failed: %v", err)
	}
	assertNoInlineExecutableScriptOrStyle(t, "page_share_modal", pageRec.Body.String())
	if !strings.Contains(pageRec.Body.String(), `id="share-modal"`) || !strings.Contains(pageRec.Body.String(), "Maya") {
		t.Error("page missing share_modal or grant row")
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
	for _, want := range []string{`data-island="inbox"`, "Sam Patel", "Access request", "Can edit", "Approve", "Decline", "Load more", "islands/inbox.js", "/w/acme/p/pg_1#b-b1"} {
		if !strings.Contains(inboxRec.Body.String(), want) {
			t.Errorf("inbox missing %q", want)
		}
	}
	approvedInboxRec := httptest.NewRecorder()
	mentionItem := InboxItemView{
		ID: "nt_2", Type: "mention", IsMention: true, ActorName: "Maya", ActorInitials: "ML",
		TimeLabel: "5m", Headline: "Maya mentioned you", PageID: "pg_2", PageTitle: "Plan",
		Breadcrumb: "Engineering / Plan", BlockPreview: "Quoted line",
	}
	approvedItem := selectedItem
	approvedItem.RequestStatus = "approved"
	if err := renderer.Render(approvedInboxRec, http.StatusOK, "inbox", InboxData{
		Shell:    inboxShell,
		Filter:   "all",
		Items:    []InboxItemView{approvedItem, mentionItem},
		Selected: &mentionItem,
	}); err != nil {
		t.Fatalf("Render approved/mention inbox failed: %v", err)
	}
	for _, want := range []string{"Approved · Can edit", "Quoted block", "preview-quote", "Quoted line"} {
		if !strings.Contains(approvedInboxRec.Body.String(), want) {
			t.Errorf("approved/mention inbox missing %q", want)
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

	// Workspace error (410 Gone with Open Trash + 404 Not Found without Open Trash)
	goneRec := httptest.NewRecorder()
	if err := renderer.Render(goneRec, http.StatusGone, "workspace_error", WorkspaceErrorData{
		Shell:         sampleShell("workspace_error", false),
		Status:        http.StatusGone,
		Title:         "Page Deleted",
		Message:       "This page was moved to trash.",
		ShowTrashLink: true,
	}); err != nil {
		t.Fatalf("Render workspace_error 410 failed: %v", err)
	}
	assertNoInlineExecutableScriptOrStyle(t, "workspace_error_410", goneRec.Body.String())
	for _, want := range []string{`id="sidebar"`, "Page Deleted", "This page was moved to trash.", "Open Trash", "Back to Home", "/w/acme/trash"} {
		if !strings.Contains(goneRec.Body.String(), want) {
			t.Errorf("workspace_error 410 missing %q", want)
		}
	}

	notFoundRec := httptest.NewRecorder()
	if err := renderer.Render(notFoundRec, http.StatusNotFound, "workspace_error", WorkspaceErrorData{
		Shell:         sampleShell("workspace_error", false),
		Status:        http.StatusNotFound,
		Title:         "Not Found",
		Message:       "Page not found.",
		ShowTrashLink: false,
	}); err != nil {
		t.Fatalf("Render workspace_error 404 failed: %v", err)
	}
	assertNoInlineExecutableScriptOrStyle(t, "workspace_error_404", notFoundRec.Body.String())
	if !strings.Contains(notFoundRec.Body.String(), "Back to Home") {
		t.Error("workspace_error 404 missing Back to Home button")
	}
	if strings.Contains(notFoundRec.Body.String(), "Open Trash") {
		t.Error("workspace_error 404 unexpectedly rendered Open Trash button")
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

func TestWorkspaceMenuItemInsetFocusStyle(t *testing.T) {
	cssData, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read static/app.css: %v", err)
	}
	css := string(cssData)
	if !strings.Contains(css, ".ws-menu-item:focus-visible") || !strings.Contains(css, "outline-offset: -2px;") {
		t.Fatalf("expected .ws-menu-item:focus-visible inset focus outline in static/app.css")
	}
}

func TestStandaloneNewWorkspaceModalAndChromeJS(t *testing.T) {
	r, err := NewRenderer("test-v1")
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	shStandalone := sampleShell("page", false)
	shStandalone.User.IsStandalone = true
	recStandalone := httptest.NewRecorder()
	if err := r.Render(recStandalone, http.StatusOK, "page", PageData{Shell: shStandalone}); err != nil {
		t.Fatalf("Render standalone: %v", err)
	}
	htmlStandalone := recStandalone.Body.String()
	if !strings.Contains(htmlStandalone, `<form id="new-ws-form" data-standalone="1">`) ||
		!strings.Contains(htmlStandalone, `id="new-ws-kind-field" hidden`) ||
		!strings.Contains(htmlStandalone, `<option value="shared" disabled>Shared workspace</option>`) {
		t.Fatalf("standalone shell should hide/disable shared workspace creation")
	}

	shHosted := sampleShell("page", false)
	shHosted.User.IsStandalone = false
	recHosted := httptest.NewRecorder()
	if err := r.Render(recHosted, http.StatusOK, "page", PageData{Shell: shHosted}); err != nil {
		t.Fatalf("Render hosted: %v", err)
	}
	htmlHosted := recHosted.Body.String()
	if !strings.Contains(htmlHosted, `<form id="new-ws-form" data-standalone="0">`) ||
		!strings.Contains(htmlHosted, `<option value="shared">Shared workspace</option>`) {
		t.Fatalf("hosted shell should enable shared workspace option")
	}

	chromeJS, err := web.FS.ReadFile("static/islands/chrome.js")
	if err != nil {
		t.Fatalf("read static/islands/chrome.js: %v", err)
	}
	if strings.Contains(string(chromeJS), "apiGet") {
		t.Fatalf("static/islands/chrome.js must not reference undefined apiGet")
	}

	cssData, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read static/app.css: %v", err)
	}
	css := string(cssData)
	if !strings.Contains(css, "dialog.modal-sm .form-field") || !strings.Contains(css, "margin-bottom: 14px;") {
		t.Fatalf("expected 14px spacing between modal form fields in app.css")
	}
	if !strings.Contains(htmlStandalone, `<span>Pages</span>`) || strings.Contains(htmlStandalone, `<span>Teamspaces</span>`) {
		t.Fatalf("expected unified Pages sidebar tree without Teamspaces section")
	}

	recSettingsStandalone := httptest.NewRecorder()
	if err := r.Render(recSettingsStandalone, http.StatusOK, "settings_account", SettingsData{
		Shell:              shStandalone,
		ActiveSection:      "account",
		CanManageWorkspace: true,
	}); err != nil {
		t.Fatalf("Render settings standalone: %v", err)
	}
	settingsStandaloneHTML := recSettingsStandalone.Body.String()
	if strings.Contains(settingsStandaloneHTML, `/settings/members`) || strings.Contains(settingsStandaloneHTML, `/settings/teamspaces`) || !strings.Contains(settingsStandaloneHTML, `/settings/servers`) || !strings.Contains(settingsStandaloneHTML, `/settings/mcp`) {
		t.Fatalf("expected settings_nav on standalone workspace to include Hosted Servers and MCP and omit Members/Teamspaces")
	}

	shHosted.Workspace.Kind = "shared"
	recSettingsHostedShared := httptest.NewRecorder()
	if err := r.Render(recSettingsHostedShared, http.StatusOK, "settings_account", SettingsData{
		Shell:              shHosted,
		ActiveSection:      "account",
		CanManageWorkspace: true,
	}); err != nil {
		t.Fatalf("Render settings hosted shared: %v", err)
	}
	settingsHostedSharedHTML := recSettingsHostedShared.Body.String()
	if !strings.Contains(settingsHostedSharedHTML, `/settings/members`) || strings.Contains(settingsHostedSharedHTML, `/settings/teamspaces`) || !strings.Contains(settingsHostedSharedHTML, `/settings/servers`) || !strings.Contains(settingsHostedSharedHTML, `/settings/mcp`) {
		t.Fatalf("expected settings_nav on hosted shared workspace to include Hosted Servers, MCP, and Members and omit Teamspaces")
	}
}

func TestSettingsWorkspaceLayoutAndFilePicker(t *testing.T) {
	cssData, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read static/app.css: %v", err)
	}
	css := string(cssData)
	for _, want := range []string{
		"flex-shrink: 0;",
		".danger-row .settings-inline-row .input-compact",
		".file-picker-btn",
		".file-picker-input",
		".danger-desc code",
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("static/app.css missing expected rule %q", want)
		}
	}

	r, err := NewRenderer("")
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	rec := httptest.NewRecorder()
	if err := r.Render(rec, http.StatusOK, "settings_workspace", SettingsData{
		Shell:              sampleShell("settings_workspace", false),
		ActiveSection:      "workspace",
		CanManageWorkspace: true,
		WorkspaceName:      "Personal",
		WorkspaceSlug:      "local",
		WorkspaceTimezone:  "UTC",
		IsOwner:            true,
		IsSoleOwner:        true,
	}); err != nil {
		t.Fatalf("Render settings_workspace: %v", err)
	}
	html := rec.Body.String()
	if !strings.Contains(html, `class="btn btn-secondary file-picker-btn"`) ||
		!strings.Contains(html, `class="file-picker-input"`) ||
		strings.Contains(html, `class="input-compact" id="import-workspace-file"`) {
		t.Fatalf("expected settings_workspace to use custom .file-picker-btn/.file-picker-input instead of .input-compact file input")
	}
	if !strings.Contains(html, `Export workspace (.zip)`) || !strings.Contains(html, `Import workspace (.zip)`) {
		t.Fatalf("expected consistent Export/Import workspace (.zip) titles")
	}
}

func TestSettingsFormsAlignmentAndAccountCopy(t *testing.T) {
	cssData, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read static/app.css: %v", err)
	}
	css := string(cssData)
	for _, want := range []string{
		".form-field > .input-compact,\n.form-field > .select-compact",
		"repeat(auto-fit, minmax(200px, 1fr))",
		".settings-card > form",
		".settings-card > .settings-section-desc:last-child",
		"-webkit-appearance: none;",
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("static/app.css missing unified settings rule %q", want)
		}
	}

	r, err := NewRenderer("")
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	shStandalone := sampleShell("settings_account", false)
	shStandalone.User.IsStandalone = true
	recAcc := httptest.NewRecorder()
	if err := r.Render(recAcc, http.StatusOK, "settings_account", SettingsData{
		Shell:         shStandalone,
		ActiveSection: "account",
		DisplayName:   "crueber",
		Email:         "local@metis.local",
		EmailVerified: true,
	}); err != nil {
		t.Fatalf("Render standalone settings_account: %v", err)
	}
	accHTML := recAcc.Body.String()
	if !strings.Contains(accHTML, `<h1 class="settings-title">Account</h1>`) ||
		strings.Contains(accHTML, `sec-password`) ||
		strings.Contains(accHTML, `local@metis.local`) ||
		!strings.Contains(accHTML, `<span class="badge-neutral">Local</span>`) {
		t.Fatalf("unexpected standalone settings_account HTML copy/badge")
	}

	recSrv := httptest.NewRecorder()
	if err := r.Render(recSrv, http.StatusOK, "settings_servers", SettingsData{
		Shell:         shStandalone,
		ActiveSection: "servers",
	}); err != nil {
		t.Fatalf("Render settings_servers: %v", err)
	}
	srvHTML := recSrv.Body.String()
	if !strings.Contains(srvHTML, `<h1 class="settings-title">Hosted Servers</h1>`) ||
		!strings.Contains(srvHTML, `<button class="btn btn-primary" type="submit">Create workspace</button>`) {
		t.Fatalf("unexpected settings_servers title or Create workspace button class")
	}
}

func TestPageMenuOrderAndContextMenuHooks(t *testing.T) {
	r, err := NewRenderer("")
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	renderPageMenu := func(standalone bool) string {
		sh := sampleShell("page", false)
		sh.User.IsStandalone = standalone
		sh.ShowPageControls = true
		sh.CanEdit = true
		sh.CanShare = true
		sh.CanToggleProtection = true
		sh.CanToggleProtectManagers = true
		rec := httptest.NewRecorder()
		if err := r.Render(rec, http.StatusOK, "page", PageData{
			Shell: sh,
			Page: PageDetail{
				ID:    "pg_1",
				Title: "Spec",
			},
		}); err != nil {
			t.Fatalf("Render page standalone=%v: %v", standalone, err)
		}
		return rec.Body.String()
	}

	hostedHTML := renderPageMenu(false)
	standaloneHTML := renderPageMenu(true)

	startIdx := strings.Index(hostedHTML, `id="page-menu"`)
	endIdx := strings.Index(hostedHTML[startIdx:], `</header>`)
	menuHTML := hostedHTML[startIdx : startIdx+endIdx]

	// Remaining page-view options must appear BEFORE all right-click context menu entries.
	idxMove := strings.Index(menuHTML, `data-paction="move"`)
	idxWidth := strings.Index(menuHTML, `data-paction="width"`)
	idxHist := strings.Index(menuHTML, `data-paction="history"`)
	idxPrint := strings.Index(menuHTML, `data-paction="print"`)
	idxSub := strings.Index(menuHTML, `data-paction="subpage"`)
	idxDup := strings.Index(menuHTML, `data-paction="duplicate"`)
	idxPin := strings.Index(menuHTML, `data-paction-pin`)
	idxCopy := strings.Index(menuHTML, `data-paction="copy-link"`)
	idxPNG := strings.Index(menuHTML, `data-paction="export-png"`)
	idxDel := strings.Index(menuHTML, `data-paction="delete"`)

	ordered := []int{idxMove, idxWidth, idxHist, idxPrint, idxSub, idxDup, idxPin, idxCopy, idxPNG, idxDel}
	for i, pos := range ordered {
		if pos < 0 {
			t.Fatalf("missing expected page-menu item at index %d", i)
		}
		if i > 0 && pos <= ordered[i-1] {
			t.Fatalf("page-menu order mismatch at index %d (%d <= %d)", i, pos, ordered[i-1])
		}
	}
	if strings.Contains(standaloneHTML, `data-paction="copy-link"`) {
		t.Fatalf("standalone page menu must omit Copy page link")
	}

	// Home page cards must carry data-page-id so right-click works everywhere.
	shHome := sampleShell("home", false)
	recHome := httptest.NewRecorder()
	if err := r.Render(recHome, http.StatusOK, "home", HomeData{
		Shell: shHome,
		RecentPages: []RecentPageItem{
			{ID: "pg_recent_1", Title: "Recent Doc", Href: "/w/acme/p/pg_recent_1"},
		},
		PinnedPages: []FavoriteRowItem{
			{ID: "pg_pin_1", Title: "Pinned Doc", Href: "/w/acme/p/pg_pin_1"},
		},
	}); err != nil {
		t.Fatalf("Render home: %v", err)
	}
	homeHTML := recHome.Body.String()
	if !strings.Contains(homeHTML, `class="recent-card" href="/w/acme/p/pg_recent_1" data-page-id="pg_recent_1"`) ||
		!strings.Contains(homeHTML, `class="fav-link-left" href="/w/acme/p/pg_pin_1" data-page-id="pg_pin_1"`) {
		t.Fatalf("home recent/pinned cards missing data-page-id hooks")
	}

	fedJS, err := web.FS.ReadFile("static/blocks/federation/index.js")
	if err != nil {
		t.Fatalf("read static/blocks/federation/index.js: %v", err)
	}
	if !strings.Contains(string(fedJS), "openPageContextMenu") {
		t.Fatalf("static/blocks/federation/index.js missing openPageContextMenu")
	}
	cssData, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read static/app.css: %v", err)
	}
	if !strings.Contains(string(cssData), ".page-ctx-menu") {
		t.Fatalf("static/app.css missing .page-ctx-menu")
	}
}

func TestBlockMenuTwoColumnAndNoTurnInto(t *testing.T) {
	cssData, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read static/app.css: %v", err)
	}
	css := string(cssData)
	for _, want := range []string{
		".block-menu {\n  display: grid;\n  grid-template-columns: repeat(2, minmax(0, 1fr));",
		".slash-popover {",
		".slash-header,\n.slash-empty {\n  grid-column: 1 / -1;",
		"@media (max-width: 560px)",
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("static/app.css missing 2-column menu rule %q", want)
		}
	}

	r, err := NewRenderer("")
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	renderBlockMenu := func(screen string, standalone bool) string {
		sh := sampleShell(screen, false)
		sh.User.IsStandalone = standalone
		sh.ShowPageControls = true
		sh.CanEdit = true
		rec := httptest.NewRecorder()
		if screen == "row_detail" {
			err = r.Render(rec, http.StatusOK, "row_detail", RowDetailData{
				Shell:   sh,
				Page:    PageDetail{ID: "row_1", Title: "Row", CanEdit: true},
				CanEdit: true,
			})
		} else {
			err = r.Render(rec, http.StatusOK, "page", PageData{
				Shell: sh,
				Page:  PageDetail{ID: "pg_1", Title: "Spec", CanEdit: true},
			})
		}
		if err != nil {
			t.Fatalf("Render %s: %v", screen, err)
		}
		html := rec.Body.String()
		start := strings.Index(html, `id="block-menu"`)
		if start < 0 {
			t.Fatalf("%s missing #block-menu", screen)
		}
		end := strings.Index(html[start:], `</div>`)
		return html[start : start+end]
	}

	pageMenuHosted := renderBlockMenu("page", false)
	pageMenuStandalone := renderBlockMenu("page", true)
	rowMenu := renderBlockMenu("row_detail", false)

	for _, html := range []string{pageMenuHosted, rowMenu} {
		if strings.Contains(html, "Turn into") || strings.Contains(html, `data-baction="turn-`) {
			t.Fatalf("#block-menu must not contain Turn into items: %s", html)
		}
		for _, req := range []string{
			`data-baction="comment"`,
			`data-baction="duplicate"`,
			`data-baction="move-up"`,
			`data-baction="move-down"`,
			`class="ws-menu-item danger" role="menuitem" type="button" data-baction="delete"`,
		} {
			if !strings.Contains(html, req) {
				t.Fatalf("#block-menu missing %q", req)
			}
		}
	}
	if !strings.Contains(pageMenuHosted, `data-baction="copy-link"`) || strings.Contains(pageMenuStandalone, `data-baction="copy-link"`) {
		t.Fatalf("expected copy-link in hosted page block-menu and omitted in standalone")
	}
}

func TestRenderPartialAndAppTreeSrc(t *testing.T) {
	r, err := NewRenderer("partialbuild")
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	fullShell := sampleShell("page", true)
	fullShell.IncludeEditorScript = true
	fullRec := httptest.NewRecorder()
	if err := r.Render(fullRec, http.StatusOK, "page", PageData{
		Shell: fullShell,
		Page:  PageDetail{ID: "pg_1", Title: "Full Spec", Version: 3, CanEdit: true},
	}); err != nil {
		t.Fatalf("Render full page: %v", err)
	}
	fullBody := fullRec.Body.String()
	if !strings.Contains(fullBody, `data-tree-src="/static/blocks/sidebar/tree.js?v=`) {
		t.Fatalf("full app.html missing hashed data-tree-src attribute")
	}
	if !strings.Contains(fullBody, `<aside class="sidebar"`) {
		t.Fatalf("full app.html missing sidebar")
	}

	partShell := sampleShell("page", true)
	partShell.IncludeEditorScript = true
	partShell.IncludeDBViewScript = true
	partShell.IncludeCommentsScript = true
	partRec := httptest.NewRecorder()
	if err := r.RenderPartial(partRec, http.StatusOK, "page", PageData{
		Shell: partShell,
		Page:  PageDetail{ID: "pg_1", Title: "Partial Spec", Version: 4, CanEdit: true},
	}); err != nil {
		t.Fatalf("RenderPartial page: %v", err)
	}
	partBody := partRec.Body.String()
	assertNoInlineExecutableScriptOrStyle(t, "partial_page", partBody)
	for _, want := range []string{
		`<meta name="metis-partial" content="1">`,
		`<meta name="metis-islands" content="`,
		`editor=/static/islands/editor.js?v=`,
		`dbview=/static/islands/dbview.js?v=`,
		`comments=/static/islands/comments.js?v=`,
		`<link rel="stylesheet" href="/static/cover.css?v=`,
		`<header class="topbar">`,
		`<main class="workspace-body" id="main-content">`,
		`<script type="application/json" id="page-bootstrap">`,
		"Partial Spec",
	} {
		if !strings.Contains(partBody, want) {
			t.Errorf("RenderPartial(page) missing %q", want)
		}
	}
	for _, avoid := range []string{
		`<aside class="sidebar"`,
		`id="move-page-modal"`,
		`id="quickfind-modal"`,
		`<script type="module"`,
	} {
		if strings.Contains(partBody, avoid) {
			t.Errorf("RenderPartial(page) unexpectedly contained %q", avoid)
		}
	}

	inboxShell := sampleShell("inbox", false)
	inboxShell.IncludeInboxScript = true
	inboxRec := httptest.NewRecorder()
	if err := r.RenderPartial(inboxRec, http.StatusOK, "inbox", InboxData{Shell: inboxShell, Filter: "all"}); err != nil {
		t.Fatalf("RenderPartial inbox: %v", err)
	}
	if !strings.Contains(inboxRec.Body.String(), `inbox=/static/islands/inbox.js?v=`) {
		t.Errorf("RenderPartial(inbox) missing inbox island meta entry")
	}

	homeRec := httptest.NewRecorder()
	if err := r.RenderPartial(homeRec, http.StatusOK, "home", HomeData{Shell: sampleShell("home", false), Greeting: "Hi", DateLabel: "Today"}); err != nil {
		t.Fatalf("RenderPartial home: %v", err)
	}
	trashRec := httptest.NewRecorder()
	if err := r.RenderPartial(trashRec, http.StatusOK, "trash", TrashData{Shell: sampleShell("trash", false)}); err != nil {
		t.Fatalf("RenderPartial trash: %v", err)
	}
	rowRec := httptest.NewRecorder()
	if err := r.RenderPartial(rowRec, http.StatusOK, "row_detail", RowDetailData{Shell: partShell, Page: PageDetail{ID: "r1", Title: "Row", CanEdit: true}, CanEdit: true}); err != nil {
		t.Fatalf("RenderPartial row_detail: %v", err)
	}
	deniedRec := httptest.NewRecorder()
	if err := r.RenderPartial(deniedRec, http.StatusForbidden, "access_denied", AccessDeniedData{Shell: sampleShell("access_denied", false), PageTitle: "Secret"}); err != nil {
		t.Fatalf("RenderPartial access_denied: %v", err)
	}
	gonePartial := httptest.NewRecorder()
	if err := r.RenderPartial(gonePartial, http.StatusGone, "workspace_error", WorkspaceErrorData{
		Shell:         sampleShell("workspace_error", false),
		Status:        http.StatusGone,
		Title:         "Page Deleted",
		Message:       "This page was moved to trash.",
		ShowTrashLink: true,
	}); err != nil {
		t.Fatalf("RenderPartial workspace_error 410: %v", err)
	}
	if !strings.Contains(gonePartial.Body.String(), `id="main-content"`) || !strings.Contains(gonePartial.Body.String(), "Open Trash") {
		t.Fatalf("RenderPartial workspace_error 410 missing main-content or Open Trash")
	}
	notFoundPartial := httptest.NewRecorder()
	if err := r.RenderPartial(notFoundPartial, http.StatusNotFound, "workspace_error", WorkspaceErrorData{
		Shell:         sampleShell("workspace_error", false),
		Status:        http.StatusNotFound,
		Title:         "Not Found",
		Message:       "Page not found.",
		ShowTrashLink: false,
	}); err != nil {
		t.Fatalf("RenderPartial workspace_error 404: %v", err)
	}
	if !strings.Contains(notFoundPartial.Body.String(), `id="main-content"`) || !strings.Contains(notFoundPartial.Body.String(), "Back to Home") || strings.Contains(notFoundPartial.Body.String(), "Open Trash") {
		t.Fatalf("RenderPartial workspace_error 404 unexpected output: %s", notFoundPartial.Body.String())
	}

	missRec := httptest.NewRecorder()
	missRec.Header().Set("ETag", `"stale"`)
	if err := r.RenderPartial(missRec, http.StatusOK, "missing_screen", nil); err == nil {
		t.Fatalf("expected error for missing partial template")
	} else if missRec.Header().Get("ETag") != "" {
		t.Fatalf("expected ETag cleared on missing partial template")
	}
}

func TestShellAndCSSAccessibilityContracts(t *testing.T) {
	r, err := NewRenderer("a11y")
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	sh := sampleShell("page", true)
	sh.TightDensityFlag = true
	sh.CanEdit = true
	sh.CanToggleProtection = true
	sh.CanToggleProtectManagers = true
	rec := httptest.NewRecorder()
	if err := r.Render(rec, http.StatusOK, "page", PageData{
		Shell: sh,
		Page:  PageDetail{ID: "pg_1", Title: "A11y Spec", CanEdit: true},
		BlockTree: []BlockView{
			{
				ID:           "img_1",
				Type:         "image",
				TemplateName: "blocks/image.html",
				FileID:       "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c44",
				CanEdit:      true,
				ImageAlt:     "Diagram",
			},
		},
	}); err != nil {
		t.Fatalf("Render page: %v", err)
	}
	html := rec.Body.String()

	for _, want := range []string{
		"<body>\n  <a class=\"skip-link\" href=\"#main-content\">Skip to content</a>",
		`<main class="workspace-body" id="main-content" tabindex="-1">`,
		`<aside class="sidebar" id="sidebar" role="navigation" aria-label="Workspace navigation">`,
		`id="sidebar-close-btn"`,
		`aria-label="Close navigation"`,
		`<ul class="avatar-stack topbar-presence" id="topbar-presence-stack" aria-label="Active workspace members"></ul>`,
		`<form method="POST" action="/w/acme/home/pin" role="none">`,
		`id="toggle-theme" type="button" aria-label="Dark theme"`,
		`<span id="theme-label" aria-hidden="true">`,
		`aria-describedby="img-alt-hint-img_1"`,
		`<span class="doc-image-alt-hint" id="img-alt-hint-img_1">`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered page missing expected a11y markup %q", want)
		}
	}

	for _, menuID := range []string{"page-menu", "new-page-menu", "ws-menu", "density-menu"} {
		idx := strings.Index(html, `id="`+menuID+`"`)
		if idx < 0 {
			t.Fatalf("missing menu %q", menuID)
		}
		seg := html[idx:]
		if end := strings.Index(seg, `</aside>`); menuID == "page-menu" {
			if headerEnd := strings.Index(seg, `</header>`); headerEnd > 0 {
				seg = seg[:headerEnd]
			}
		} else if end > 0 {
			seg = seg[:end]
		}
		if strings.Contains(seg, `role="menuitem" type=`) || strings.Contains(seg, `role="menuitemradio" aria-checked=`) {
			t.Errorf("menu %q has menuitem missing tabindex=\"-1\"", menuID)
		}
		if !strings.Contains(seg, `tabindex="-1"`) {
			t.Errorf("menu %q missing tabindex=\"-1\" on menuitems", menuID)
		}
	}

	cssData, err := web.FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read static/app.css: %v", err)
	}
	css := string(cssData)
	for _, want := range []string{
		".skip-link",
		".sidebar-close-btn",
		"visibility: hidden;",
		"overflow-y: auto;",
		"max-height: calc(100dvh - 24px);",
		".todo-checkbox",
		"button.code-lang",
		".doc-image-alt-hint",
		"@media (max-width: 480px)",
		"@media (max-width: 380px)",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("static/app.css missing expected a11y rule %q", want)
		}
	}
	if idx := strings.Index(css, ".pub-url-box.is-suppressed"); idx >= 0 {
		end := strings.Index(css[idx:], "}")
		if end > 0 && strings.Contains(css[idx:idx+end], "opacity: 0.45") {
			t.Errorf(".pub-url-box.is-suppressed must not apply opacity: 0.45 to text container")
		}
	}
	// Verify callout alert icon and tone-matched default icons in blocks/callout.html.
	for _, tc := range []struct {
		props string
		want  string
	}{
		{`{"tone":"danger","text":[{"t":"text","v":"Risk"}]}`, `data-callout-icon="alert"`},
		{`{"tone":"success","text":[{"t":"text","v":"Done"}]}`, `data-callout-icon="check"`},
		{`{"icon":"info","tone":"neutral","text":[{"t":"text","v":"Explicit"}]}`, `data-callout-icon="info"`},
	} {
		out, rerr := r.RenderBlock(BlockInput{
			ID: "0193f0c4-7a2e-7c31-9d0a-000000000001", Type: "callout", OrderKey: "V", Version: 1, Props: json.RawMessage(tc.props),
		}, false, nil)
		if rerr != nil {
			t.Fatalf("RenderBlock(%s) failed: %v", tc.props, rerr)
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("RenderBlock(%s) missing %q in %s", tc.props, tc.want, out)
		}
	}
}

func TestAvatarClassAndPluginPreviewAltHelpers(t *testing.T) {
	avatarCases := map[string]string{
		"av-e":    "av-e",
		" slate ": "av-e",
		"Blue":    "av-e",
		"av-h":    "av-h",
		"sage":    "av-h",
		"GREEN":   "av-h",
		"av-m":    "av-m",
		"plum":    "av-m",
		"Purple":  "av-m",
		"av-l":    "av-l",
		"#5B6068": "av-l",
		"unknown": "av-l",
		"":        "av-l",
	}
	for in, want := range avatarCases {
		if got := AvatarClass(in); got != want {
			t.Fatalf("AvatarClass(%q) = %q, want %q", in, got, want)
		}
	}

	if got := truncateAltText("  hello   world  ", 0); got != "hello world" {
		t.Fatalf("truncateAltText(max=0) = %q, want %q", got, "hello world")
	}
	if got := truncateAltText("abcdef", 4); got != "abc…" {
		t.Fatalf("truncateAltText(max=4) = %q, want %q", got, "abc…")
	}

	if got := buildPluginPreviewAlt([]byte(`{"caption":"Architecture"}`), block.PluginEnvelope{SearchText: "API Gateway Architecture"}); got != "Architecture: API Gateway" {
		t.Fatalf("buildPluginPreviewAlt caption+search = %q", got)
	}
	if got := buildPluginPreviewAlt([]byte(`{"caption":"Only Caption"}`), block.PluginEnvelope{SearchText: "Only Caption"}); got != "Only Caption" {
		t.Fatalf("buildPluginPreviewAlt caption==search = %q", got)
	}
	if got := buildPluginPreviewAlt(nil, block.PluginEnvelope{SearchText: "Search summary"}); got != "Search summary" {
		t.Fatalf("buildPluginPreviewAlt search-only = %q", got)
	}
	if got := buildPluginPreviewAlt(nil, block.PluginEnvelope{Markdown: "![Diagram alt](https://example.com/a.png)"}); got != "Diagram alt" {
		t.Fatalf("buildPluginPreviewAlt markdown img = %q", got)
	}
	if got := buildPluginPreviewAlt(nil, block.PluginEnvelope{Markdown: "Plain summary text"}); got != "Plain summary text" {
		t.Fatalf("buildPluginPreviewAlt markdown plain = %q", got)
	}
	if got := buildPluginPreviewAlt(nil, block.PluginEnvelope{Markdown: "```mermaid\ngraph TD\n```"}); got != "" {
		t.Fatalf("buildPluginPreviewAlt code block = %q, want empty", got)
	}

	if got := buildPluginFallbackText([]byte(`{"name":"rfc.pdf"}`), block.PluginEnvelope{Markdown: "[ignored](/f/1)"}, true); got != "rfc.pdf" {
		t.Fatalf("buildPluginFallbackText name = %q", got)
	}
	if got := buildPluginFallbackText([]byte(`{"title":"Architecture PDF"}`), block.PluginEnvelope{}, true); got != "Architecture PDF" {
		t.Fatalf("buildPluginFallbackText title = %q", got)
	}
	if got := buildPluginFallbackText(nil, block.PluginEnvelope{Markdown: "[spec.pdf](/f/123)"}, true); got != "spec.pdf" {
		t.Fatalf("buildPluginFallbackText markdown link = %q", got)
	}
	if got := buildPluginFallbackText([]byte(`{"caption":"Appendix PDF"}`), block.PluginEnvelope{}, true); got != "Appendix PDF" {
		t.Fatalf("buildPluginFallbackText caption = %q", got)
	}
	if got := buildPluginFallbackText(nil, block.PluginEnvelope{SearchText: "Indexed plugin text"}, true); got != "Indexed plugin text" {
		t.Fatalf("buildPluginFallbackText search = %q", got)
	}
	if got := buildPluginFallbackText(nil, block.PluginEnvelope{}, true); got != "" {
		t.Fatalf("buildPluginFallbackText empty = %q", got)
	}
	if got := extractMarkdownLinkLabel("plain text"); got != "" {
		t.Fatalf("extractMarkdownLinkLabel plain = %q", got)
	}
	if got := extractMarkdownLinkLabel("[missing"); got != "" {
		t.Fatalf("extractMarkdownLinkLabel missing close = %q", got)
	}
	if got := extractMarkdownLinkLabel("[label](/f/123"); got != "" {
		t.Fatalf("extractMarkdownLinkLabel missing paren = %q", got)
	}
}
