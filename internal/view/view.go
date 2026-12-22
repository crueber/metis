package view

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/web"
)

type screenTemplate struct {
	tmpl   *template.Template
	layout string
}

// Renderer compiles and renders HTML templates embedded from web.FS.
type Renderer struct {
	templates        map[string]screenTemplate
	partialTemplates map[string]screenTemplate
	blockTemplate    *template.Template
	fragments        *template.Template
	buildID          string
	assetHashes      map[string]string
}

// NewRenderer parses all auth, application, and block templates with their layouts and partials.
func NewRenderer(buildID string) (*Renderer, error) {
	if buildID == "" {
		buildID = "dev"
	}

	assetHashes := make(map[string]string)
	if err := fs.WalkDir(web.FS, "static", func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			return nil
		}
		raw, rerr := web.FS.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		sum := sha256.Sum256(raw)
		rel := strings.TrimPrefix(p, "static/")
		assetHashes[rel] = hex.EncodeToString(sum[:])[:12]
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to hash static assets: %w", err)
	}

	funcMap := template.FuncMap{
		"asset": func(name string) string {
			clean := strings.TrimPrefix(name, "/")
			if h, ok := assetHashes[clean]; ok {
				return fmt.Sprintf("/static/%s?v=%s", clean, h)
			}
			return fmt.Sprintf("/static/%s?v=%s", clean, buildID)
		},
		"dict": func(values ...any) (map[string]any, error) {
			if len(values)%2 != 0 {
				return nil, fmt.Errorf("dict expects even number of arguments")
			}
			dict := make(map[string]any, len(values)/2)
			for i := 0; i < len(values); i += 2 {
				key, ok := values[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict keys must be strings")
				}
				dict[key] = values[i+1]
			}
			return dict, nil
		},
		"formatTime": func(t time.Time, format string) string {
			if format == "" {
				format = time.RFC3339
			}
			return t.Format(format)
		},
		"hasPrefix": func(s, prefix string) bool {
			return strings.HasPrefix(s, prefix)
		},
		"joinSpaces": func(parts []string) string {
			return strings.Join(parts, " ")
		},
		"teamDotClass": func(color string) string {
			switch strings.ToLower(strings.TrimSpace(color)) {
			case "sage", "#3f6e56", "#6ea889", "green":
				return "dot-sage"
			case "slate", "#5b6068", "#9ca3af", "gray", "grey":
				return "dot-slate"
			case "amber", "#8c6226", "#d2a35b", "gold", "yellow":
				return "dot-amber"
			case "plum", "#6d6294", "purple", "violet":
				return "dot-plum"
			default:
				return "dot-accent"
			}
		},
		"avatarClass": func(color string) string {
			switch strings.ToLower(strings.TrimSpace(color)) {
			case "av-e", "slate", "blue":
				return "av-e"
			case "av-h", "sage", "green":
				return "av-h"
			case "av-m", "plum", "purple":
				return "av-m"
			default:
				return "av-l"
			}
		},
	}

	templatesMap := make(map[string]screenTemplate)
	partialTemplatesMap := make(map[string]screenTemplate)

	authScreens := []string{
		"login",
		"signup",
		"verify_email",
		"password_reset",
		"password_reset_confirm",
		"error",
		"invite_accept",
		"oauth_consent",
	}

	authLayoutContent, err := web.FS.ReadFile("templates/layouts/auth.html")
	if err != nil {
		return nil, fmt.Errorf("failed to read auth layout: %w", err)
	}

	for _, screen := range authScreens {
		screenPath := fmt.Sprintf("templates/screens/%s.html", screen)
		screenContent, err := web.FS.ReadFile(screenPath)
		if err != nil {
			return nil, fmt.Errorf("failed to read screen %s: %w", screen, err)
		}

		tmpl := template.New("auth.html").Funcs(funcMap)
		if tmpl, err = tmpl.Parse(string(authLayoutContent)); err != nil {
			return nil, fmt.Errorf("failed to parse layout for %s: %w", screen, err)
		}
		if tmpl, err = tmpl.New(screen + ".html").Parse(string(screenContent)); err != nil {
			return nil, fmt.Errorf("failed to parse screen %s: %w", screen, err)
		}
		templatesMap[screen] = screenTemplate{tmpl: tmpl, layout: "auth.html"}
	}

	appLayoutContent, err := web.FS.ReadFile("templates/layouts/app.html")
	if err != nil {
		return nil, fmt.Errorf("failed to read app layout: %w", err)
	}
	partialLayoutContent, err := web.FS.ReadFile("templates/layouts/partial.html")
	if err != nil {
		return nil, fmt.Errorf("failed to read partial layout: %w", err)
	}

	partialPaths := []string{
		"templates/partials/sidebar.html",
		"templates/partials/topbar.html",
		"templates/partials/settings_nav.html",
		"templates/partials/block_node.html",
		"templates/partials/slash_menu.html",
		"templates/partials/drawer.html",
		"templates/partials/quickfind.html",
		"templates/partials/share_modal.html",
	}
	blockPaths := []string{
		"templates/blocks/paragraph.html",
		"templates/blocks/heading.html",
		"templates/blocks/toggle.html",
		"templates/blocks/blockquote.html",
		"templates/blocks/column_list.html",
		"templates/blocks/column.html",
		"templates/blocks/equation.html",
		"templates/blocks/toc.html",
		"templates/blocks/bookmark.html",
		"templates/blocks/bullet_list.html",
		"templates/blocks/numbered_list.html",
		"templates/blocks/todo.html",
		"templates/blocks/callout.html",
		"templates/blocks/code.html",
		"templates/blocks/divider.html",
		"templates/blocks/image.html",
		"templates/blocks/file.html",
		"templates/blocks/database.html",
		"templates/blocks/table.html",
		"templates/blocks/plugin.html",
		"templates/blocks/unknown.html",
	}

	allPartials := make(map[string]string, len(partialPaths)+len(blockPaths))
	for _, p := range append(partialPaths, blockPaths...) {
		content, err := web.FS.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("failed to read template %s: %w", p, err)
		}
		allPartials[p] = string(content)
	}

	blockTmpl := template.New("block_node").Funcs(funcMap)
	for _, p := range append([]string{"templates/partials/block_node.html", "templates/partials/drawer.html"}, blockPaths...) {
		if blockTmpl, err = blockTmpl.New(p).Parse(allPartials[p]); err != nil {
			return nil, fmt.Errorf("failed to parse block template %s: %w", p, err)
		}
	}

	appScreens := []string{
		"home",
		"page",
		"row_detail",
		"search",
		"trash",
		"inbox",
		"access_denied",
		"workspace_error",
		"settings_account",
		"settings_servers",
		"settings_mcp",
		"settings_members",
		"settings_workspace",
		"settings_audit",
	}

	compileScreen := func(layoutName string, layoutBody []byte, screen string, screenContent []byte) (screenTemplate, error) {
		tmpl := template.New(layoutName).Funcs(funcMap)
		if tmpl, err = tmpl.Parse(string(layoutBody)); err != nil {
			return screenTemplate{}, fmt.Errorf("failed to parse %s for %s: %w", layoutName, screen, err)
		}
		for p, body := range allPartials {
			if tmpl, err = tmpl.New(p).Parse(body); err != nil {
				return screenTemplate{}, fmt.Errorf("failed to parse partial %s for %s: %w", p, screen, err)
			}
		}
		if tmpl, err = tmpl.New(screen + ".html").Parse(string(screenContent)); err != nil {
			return screenTemplate{}, fmt.Errorf("failed to parse screen %s: %w", screen, err)
		}
		return screenTemplate{tmpl: tmpl, layout: layoutName}, nil
	}

	for _, screen := range appScreens {
		screenPath := fmt.Sprintf("templates/screens/%s.html", screen)
		screenContent, err := web.FS.ReadFile(screenPath)
		if err != nil {
			return nil, fmt.Errorf("failed to read screen %s: %w", screen, err)
		}

		fullEntry, err := compileScreen("app.html", appLayoutContent, screen, screenContent)
		if err != nil {
			return nil, err
		}
		templatesMap[screen] = fullEntry

		partialEntry, err := compileScreen("partial.html", partialLayoutContent, screen, screenContent)
		if err != nil {
			return nil, err
		}
		partialTemplatesMap[screen] = partialEntry
	}

	// Separate chrome-free public renderer (ADR-006): NO sidebar, NO app JS, NO member chrome.
	publicLayoutContent, err := web.FS.ReadFile("templates/layouts/public.html")
	if err != nil {
		return nil, fmt.Errorf("failed to read public layout: %w", err)
	}
	publicScreenContent, err := web.FS.ReadFile("templates/screens/public_page.html")
	if err != nil {
		return nil, fmt.Errorf("failed to read screen public_page: %w", err)
	}
	pubTmpl := template.New("public.html").Funcs(funcMap)
	if pubTmpl, err = pubTmpl.Parse(string(publicLayoutContent)); err != nil {
		return nil, fmt.Errorf("failed to parse public layout: %w", err)
	}
	for _, p := range append([]string{"templates/partials/block_node.html"}, blockPaths...) {
		if pubTmpl, err = pubTmpl.New(p).Parse(allPartials[p]); err != nil {
			return nil, fmt.Errorf("failed to parse block partial %s for public_page: %w", p, err)
		}
	}
	if pubTmpl, err = pubTmpl.New("public_page.html").Parse(string(publicScreenContent)); err != nil {
		return nil, fmt.Errorf("failed to parse screen public_page: %w", err)
	}
	templatesMap["public_page"] = screenTemplate{tmpl: pubTmpl, layout: "public.html"}

	return &Renderer{
		templates:        templatesMap,
		partialTemplates: partialTemplatesMap,
		blockTemplate:    blockTmpl,
		fragments:        blockTmpl,
		buildID:          buildID,
		assetHashes:      assetHashes,
	}, nil
}

var bufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

// Render writes the rendered HTML screen with the given status code.
func (r *Renderer) Render(w http.ResponseWriter, status int, name string, data any) error {
	return r.renderScreen(w, status, name, r.templates, data)
}

// RenderPartial writes a minimal partial HTML screen for X-Metis-Partial soft navigation.
func (r *Renderer) RenderPartial(w http.ResponseWriter, status int, name string, data any) error {
	return r.renderScreen(w, status, name, r.partialTemplates, data)
}

func (r *Renderer) renderScreen(w http.ResponseWriter, status int, name string, table map[string]screenTemplate, data any) error {
	entry, ok := table[name]
	if !ok {
		w.Header().Del("ETag")
		w.Header().Set("Cache-Control", "no-store")
		return fmt.Errorf("template not found: %s", name)
	}

	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)

	if err := entry.tmpl.ExecuteTemplate(buf, entry.layout, data); err != nil {
		slog.Error("template execution failed", "screen", name, "layout", entry.layout, "error", err)
		w.Header().Del("ETag")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body><h1>Internal Server Error</h1></body></html>"))
		return err
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if name == "page" || name == "row_detail" {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'self'; form-action 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'self'; frame-ancestors 'self'")
	}
	w.WriteHeader(status)
	_, err := io.Copy(w, buf)
	return err
}

// RenderBlock renders a single BlockInput (validating via internal/block first) into HTML.
// If validation fails, an error is returned and zero partial HTML is emitted.
func (r *Renderer) RenderBlock(in BlockInput, canEdit bool, lease *ActiveLease) (string, error) {
	bv, err := BuildBlockView(in, canEdit, lease)
	if err != nil {
		return "", err
	}
	if !block.IsKnown(in.Type) && bv.TemplateName != "blocks/unknown.html" {
		return "", fmt.Errorf("unexpected block template %s", bv.TemplateName)
	}
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)

	if err := r.blockTemplate.ExecuteTemplate(buf, "block_node", bv); err != nil {
		return "", fmt.Errorf("render block %s: %w", in.ID, err)
	}
	return buf.String(), nil
}

// RenderFragment renders a standalone HTML fragment partial (e.g. "drawer", "drawer_comments", "drawer_backlinks").
func (r *Renderer) RenderFragment(w http.ResponseWriter, status int, name string, data any) error {
	target := name
	if name == "drawer_comments" || name == "drawer_backlinks" {
		target = "drawer"
	}
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)

	if err := r.fragments.ExecuteTemplate(buf, target, data); err != nil {
		slog.Error("fragment execution failed", "fragment", name, "error", err)
		w.Header().Del("ETag")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	_, err := io.Copy(w, buf)
	return err
}

// WriteSecurityHeaders writes Metis's strict CSP and security headers.
func WriteSecurityHeaders(w http.ResponseWriter, isPublic bool, isDev bool) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'self'; form-action 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if isPublic {
		w.Header().Set("Referrer-Policy", "no-referrer")
	} else {
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	}
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if !isDev {
		w.Header().Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload")
	}
}
