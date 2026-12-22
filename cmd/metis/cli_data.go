package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// reorderFlags moves flags before positional args so both `metis pages get <id> --json`
// and `metis pages get --json <id>` work naturally for agents and humans.
func reorderFlags(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			name := strings.TrimLeft(a, "-")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				flags = append(flags, a)
				continue
			}
			flags = append(flags, a)
			if !boolFlags[name] && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func bindCommonFlags(fs *flag.FlagSet, opts *cliOptions) {
	fs.BoolVar(&opts.JSON, "json", false, "output structured JSON")
	fs.StringVar(&opts.URL, "url", "", "remote Metis server URL (web mode)")
	fs.StringVar(&opts.DataDir, "data-dir", "", "local Metis data directory")
	fs.StringVar(&opts.DBPath, "db", "", "local Metis SQLite database path")
	fs.StringVar(&opts.Workspace, "workspace", "", "workspace slug or ID")
	fs.StringVar(&opts.Workspace, "w", "", "workspace slug or ID (shorthand)")
	fs.StringVar(&opts.AsEmail, "as", "", "local user email override")
}

func writeCLIJSON(w io.Writer, v any) int {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return 1
	}
	return 0
}

func runAuth(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: metis auth <login|status|logout> [flags]")
		return 2
	}
	if isHelpArg(args[0]) || (len(args) == 1 && args[0] == "help") {
		printAuthUsage(stdout)
		return 0
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "login":
		fs := flag.NewFlagSet("auth login", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var urlStr, token, tokFile, ws string
		var tokStdin, asJSON bool
		fs.StringVar(&urlStr, "url", "", "Metis web server URL (e.g. https://notes.example.com)")
		fs.StringVar(&token, "token", "", "OAuth Bearer access token (deprecated: prefer --token-file, --token-stdin, or METIS_TOKEN)")
		fs.StringVar(&tokFile, "token-file", "", "read Bearer access token from file")
		fs.BoolVar(&tokStdin, "token-stdin", false, "read Bearer access token from stdin")
		fs.StringVar(&ws, "workspace", "", "default workspace slug or ID")
		fs.StringVar(&ws, "w", "", "default workspace slug or ID")
		fs.BoolVar(&asJSON, "json", false, "output JSON")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis auth login [flags]",
				"Sign in to a remote Metis server using an OAuth Bearer token and save the profile.")
		}
		if helpRequested(rest, fs, stdout) || helpWordRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"token-stdin": true, "json": true})); err != nil {
			return parseExit(err)
		}
		if urlStr == "" && getenv != nil {
			urlStr = strings.TrimSpace(getenv("METIS_URL"))
		}
		resolvedToken, err := resolveSecretInput(secretInputSpec{
			Name:      "bearer token",
			RawFlag:   "--token",
			FileFlag:  "--token-file",
			StdinFlag: "--token-stdin",
			RawValue:  token,
			FilePath:  tokFile,
			FromStdin: tokStdin,
			EnvVars:   []string{"METIS_TOKEN"},
			MaxBytes:  4096,
		}, stdin, stderr, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "read token: %v\n", err)
			return 2
		}
		token = resolvedToken
		if urlStr == "" || token == "" {
			fmt.Fprintln(stderr, "usage: metis auth login --url <url> (--token-file <path> | --token-stdin | METIS_TOKEN) [--workspace <slug>]")
			return 2
		}
		ctx := context.Background()
		prof, err := loginRemoteWithToken(ctx, urlStr, token, ws)
		if err != nil {
			fmt.Fprintf(stderr, "auth login error: %v\n", err)
			return 1
		}
		path, err := saveCLIProfile(getenv, prof)
		if err != nil {
			fmt.Fprintf(stderr, "save profile error: %v\n", err)
			return 1
		}
		if asJSON {
			return writeCLIJSON(stdout, map[string]any{
				"authenticated": true,
				"mode":          "remote",
				"url":           prof.URL,
				"actor":         prof.Email,
				"workspace":     prof.Workspace,
				"profile_path":  path,
			})
		}
		fmt.Fprintf(stdout, "Signed in to %s (profile saved to %s)\n", prof.URL, path)
		return 0

	case "status":
		fs := flag.NewFlagSet("auth status", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		bindCommonFlags(fs, &opts)
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis auth status [flags]",
				"Show the active mode, target, actor, and workspaces.")
		}
		if helpRequested(rest, fs, stdout) || helpWordRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		ctx := context.Background()
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			if opts.JSON {
				_ = writeCLIJSON(stdout, map[string]any{"ok": false, "error": err.Error()})
				return 1
			}
			fmt.Fprintf(stderr, "status error: %v\n", err)
			return 1
		}
		defer be.Close()
		wss, err := be.ListWorkspaces(ctx)
		if err != nil {
			if opts.JSON {
				_ = writeCLIJSON(stdout, map[string]any{
					"ok":     false,
					"mode":   be.Mode(),
					"target": be.Target(),
					"actor":  be.Actor(),
					"error":  err.Error(),
				})
				return 1
			}
			fmt.Fprintf(stderr, "connection check failed: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, map[string]any{
				"ok":         true,
				"mode":       be.Mode(),
				"target":     be.Target(),
				"actor":      be.Actor(),
				"workspaces": wss,
			})
		}
		fmt.Fprintf(stdout, "mode=%s target=%s actor=%s workspaces=%d\n", be.Mode(), be.Target(), be.Actor(), len(wss))
		return 0

	case "logout":
		fs := flag.NewFlagSet("auth logout", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var asJSON bool
		fs.BoolVar(&asJSON, "json", false, "output JSON")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis auth logout [flags]",
				"Revoke the saved remote session and remove the CLI profile.")
		}
		if helpRequested(rest, fs, stdout) || helpWordRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		revokedRemote := false
		if prof, _, perr := loadCLIProfile(getenv); perr == nil && prof != nil && prof.URL != "" && (prof.AccessToken != "" || prof.SessionCookie != "") {
			if rerr := logoutRemote(context.Background(), *prof); rerr != nil {
				fmt.Fprintf(stderr, "warning: could not revoke remote session on %s: %v\n", prof.URL, rerr)
			} else {
				revokedRemote = true
			}
		}
		path, err := removeCLIProfile(getenv)
		if err != nil {
			fmt.Fprintf(stderr, "logout error: %v\n", err)
			return 1
		}
		if asJSON {
			return writeCLIJSON(stdout, map[string]any{"logged_out": true, "revoked_remote": revokedRemote, "profile_path": path})
		}
		fmt.Fprintf(stdout, "Cleared remote CLI profile (%s); CLI will now use local mode by default.\n", path)
		return 0

	default:
		fmt.Fprintf(stderr, "unknown auth subcommand %q (expected login, status, or logout)\n", sub)
		return 2
	}
}

func runWorkspaces(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("workspaces", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts cliOptions
	bindCommonFlags(fs, &opts)
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis workspaces [flags]",
			"List workspaces accessible to the active user.")
	}
	if helpRequested(args, fs, stdout) || helpWordRequested(args, fs, stdout) {
		return 0
	}
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return parseExit(err)
	}
	ctx := context.Background()
	be, err := openCLIBackend(ctx, opts, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	defer be.Close()

	wss, err := be.ListWorkspaces(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "list workspaces error: %v\n", err)
		return 1
	}
	if opts.JSON {
		return writeCLIJSON(stdout, map[string]any{"workspaces": wss})
	}
	for _, ws := range wss {
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", ws.Slug, ws.Name, ws.ID)
	}
	return 0
}

func runPages(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: metis pages <ls|get|create|append|update|delete> [flags]")
		return 2
	}
	if isHelpArg(args[0]) || (len(args) == 1 && args[0] == "help") {
		printPagesUsage(stdout)
		return 0
	}
	sub := args[0]
	rest := args[1:]
	ctx := context.Background()

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("pages ls", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var kind string
		bindCommonFlags(fs, &opts)
		fs.StringVar(&kind, "kind", "", "filter by kind (doc, collection)")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis pages ls [flags]",
				"List pages visible to the active user.")
		}
		if helpRequested(rest, fs, stdout) || helpWordRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		res, err := be.ListPages(ctx, opts.Workspace, kind)
		if err != nil {
			fmt.Fprintf(stderr, "pages ls error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, res)
		}
		for _, p := range res.Pages {
			indent := strings.Repeat("  ", p.Depth)
			fmt.Fprintf(stdout, "%s%s\t%s\t%s\t%s\n", indent, p.Title, p.Kind, p.Slug, p.ID)
		}
		return 0

	case "get", "read":
		fs := flag.NewFlagSet("pages get", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		bindCommonFlags(fs, &opts)
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis pages get <page-id-or-slug> [flags]",
				"Print a page as Markdown or JSON.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 1 {
			fmt.Fprintln(stderr, "usage: metis pages get <page-id-or-slug> [--json]")
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		detail, err := be.GetPage(ctx, opts.Workspace, fs.Arg(0))
		if err != nil {
			fmt.Fprintf(stderr, "pages get error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, detail)
		}
		fmt.Fprintf(stdout, "# %s\n", detail.Page.Title)
		if detail.Markdown != "" {
			fmt.Fprintf(stdout, "\n%s\n", detail.Markdown)
		}
		return 0

	case "create", "new":
		fs := flag.NewFlagSet("pages create", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var in cliCreatePageInput
		var bodyStdin bool
		bindCommonFlags(fs, &opts)
		fs.StringVar(&in.Title, "title", "", "page title")
		fs.StringVar(&in.ParentID, "parent", "", "parent page ID or slug")
		fs.StringVar(&in.Template, "template", "", "template: blank, meeting, brief, daily")
		fs.StringVar(&in.Icon, "icon", "", "optional emoji icon")
		fs.StringVar(&in.BodyMD, "body", "", "initial Markdown body")
		fs.BoolVar(&bodyStdin, "body-stdin", false, "read initial Markdown body from stdin")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis pages create [flags]",
				"Create a page, optionally from a template or with a Markdown body.")
		}
		if helpRequested(rest, fs, stdout) || helpWordRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true, "body-stdin": true})); err != nil {
			return parseExit(err)
		}
		if bodyStdin {
			b, err := io.ReadAll(io.LimitReader(stdin, 2<<20))
			if err != nil {
				fmt.Fprintf(stderr, "read stdin: %v\n", err)
				return 1
			}
			in.BodyMD = string(b)
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		pg, err := be.CreatePage(ctx, opts.Workspace, in)
		if err != nil {
			fmt.Fprintf(stderr, "pages create error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, map[string]any{"page": pg})
		}
		fmt.Fprintf(stdout, "created page id=%s slug=%s title=%q\n", pg.ID, pg.Slug, pg.Title)
		return 0

	case "append":
		fs := flag.NewFlagSet("pages append", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var bodyMD string
		var bodyStdin bool
		bindCommonFlags(fs, &opts)
		fs.StringVar(&bodyMD, "body", "", "Markdown content to append")
		fs.BoolVar(&bodyStdin, "body-stdin", false, "read Markdown content from stdin")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis pages append <page-id-or-slug> [flags]",
				"Append Markdown blocks to an existing page.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true, "body-stdin": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 1 {
			fmt.Fprintln(stderr, "usage: metis pages append <page-id-or-slug> (--body <md> | --body-stdin) [--json]")
			return 2
		}
		if bodyStdin {
			b, err := io.ReadAll(io.LimitReader(stdin, 2<<20))
			if err != nil {
				fmt.Fprintf(stderr, "read stdin: %v\n", err)
				return 1
			}
			bodyMD = string(b)
		}
		if strings.TrimSpace(bodyMD) == "" {
			fmt.Fprintln(stderr, "error: --body or --body-stdin content is required")
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		res, err := be.AppendPage(ctx, opts.Workspace, fs.Arg(0), bodyMD)
		if err != nil {
			fmt.Fprintf(stderr, "pages append error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, res)
		}
		fmt.Fprintf(stdout, "appended %d block(s) to %s (version=%d)\n", res.BlocksAdded, res.PageID, res.PageVersion)
		return 0

	case "update":
		fs := flag.NewFlagSet("pages update", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var title, icon, parent string
		bindCommonFlags(fs, &opts)
		fs.StringVar(&title, "title", "", "new page title")
		fs.StringVar(&icon, "icon", "", "new page icon")
		fs.StringVar(&parent, "parent", "", "new parent page ID or slug")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis pages update <page-id-or-slug> [flags]",
				"Update a page title, icon, or parent.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 1 {
			fmt.Fprintln(stderr, "usage: metis pages update <page-id-or-slug> [--title <t>] [--icon <e>] [--parent <id>] [--json]")
			return 2
		}
		setFlags := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
		var in cliUpdatePageInput
		if setFlags["title"] {
			in.Title = &title
		}
		if setFlags["icon"] {
			in.Icon = &icon
		}
		if setFlags["parent"] {
			in.ParentID = &parent
		}
		if in.Title == nil && in.Icon == nil && in.ParentID == nil {
			fmt.Fprintln(stderr, "error: provide at least one of --title, --icon, or --parent")
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		pg, err := be.UpdatePage(ctx, opts.Workspace, fs.Arg(0), in)
		if err != nil {
			fmt.Fprintf(stderr, "pages update error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, map[string]any{"page": pg})
		}
		fmt.Fprintf(stdout, "updated page id=%s title=%q version=%d\n", pg.ID, pg.Title, pg.Version)
		return 0

	case "delete", "rm":
		fs := flag.NewFlagSet("pages delete", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		bindCommonFlags(fs, &opts)
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis pages delete <page-id-or-slug> [flags]",
				"Move a page to the trash.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 1 {
			fmt.Fprintln(stderr, "usage: metis pages delete <page-id-or-slug> [--json]")
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		if err := be.DeletePage(ctx, opts.Workspace, fs.Arg(0)); err != nil {
			fmt.Fprintf(stderr, "pages delete error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, map[string]any{"deleted": true, "page": fs.Arg(0)})
		}
		fmt.Fprintf(stdout, "moved page %s to trash\n", fs.Arg(0))
		return 0

	default:
		fmt.Fprintf(stderr, "unknown pages subcommand %q (expected ls, get, create, append, update, delete)\n", sub)
		return 2
	}
}

func runSearch(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts cliOptions
	var in cliSearchInput
	bindCommonFlags(fs, &opts)
	fs.StringVar(&in.Scope, "scope", "all", "search scope: all or title")
	fs.StringVar(&in.Type, "type", "", "filter by type: page, database, row")
	fs.IntVar(&in.Limit, "limit", 20, "maximum results (1..20)")
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis search <query> [flags]",
			"Full-text search across pages, databases, and rows.")
	}
	if helpRequested(args, fs, stdout) {
		return 0
	}
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return parseExit(err)
	}
	in.Query = strings.TrimSpace(strings.Join(fs.Args(), " "))
	if in.Query == "" {
		fmt.Fprintln(stderr, "usage: metis search <query> [--scope all|title] [--type page|database|row] [--limit N] [--json]")
		return 2
	}
	ctx := context.Background()
	be, err := openCLIBackend(ctx, opts, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	defer be.Close()
	res, err := be.Search(ctx, opts.Workspace, in)
	if err != nil {
		fmt.Fprintf(stderr, "search error: %v\n", err)
		return 1
	}
	if opts.JSON {
		return writeCLIJSON(stdout, res)
	}
	for _, h := range res.Results {
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", h.Title, h.PageID, h.Snippet)
	}
	return 0
}

func parsePropFlags(rawProps []string) (map[string]string, error) {
	props := make(map[string]string, len(rawProps))
	for _, item := range rawProps {
		k, v, ok := strings.Cut(item, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("invalid --prop %q (expected Name=Value)", item)
		}
		props[strings.TrimSpace(k)] = v
	}
	return props, nil
}

func readLimitedCLIFileOrStdin(path string, stdin io.Reader, maxBytes int64) ([]byte, error) {
	var r io.Reader
	if path == "-" {
		r = stdin
	} else {
		// #nosec G304,G703 -- user-supplied CLI --file path
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("csv exceeds %d MiB limit", maxBytes>>20)
	}
	return data, nil
}

func runDB(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: metis db <ls|rows|add-row|update-row|export-csv|import-csv> [flags]")
		return 2
	}
	if isHelpArg(args[0]) || (len(args) == 1 && args[0] == "help") {
		printDBUsage(stdout)
		return 0
	}
	sub := args[0]
	rest := args[1:]
	ctx := context.Background()

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("db ls", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		bindCommonFlags(fs, &opts)
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis db ls [flags]",
				"List databases visible to the active user.")
		}
		if helpRequested(rest, fs, stdout) || helpWordRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		colls, err := be.ListDatabases(ctx, opts.Workspace)
		if err != nil {
			fmt.Fprintf(stderr, "db ls error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, map[string]any{"collections": colls})
		}
		for _, c := range colls {
			fmt.Fprintf(stdout, "%s\t%s\t%s\n", c.Name, c.Slug, c.ID)
		}
		return 0

	case "rows":
		fs := flag.NewFlagSet("db rows", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var filter, sortBy, sortDir string
		var limit int
		bindCommonFlags(fs, &opts)
		fs.StringVar(&filter, "filter", "", "quick text filter")
		fs.StringVar(&sortBy, "sort", "", "property name or ID to sort by")
		fs.StringVar(&sortDir, "dir", "asc", "sort direction (asc|desc)")
		fs.IntVar(&limit, "limit", 100, "maximum rows")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis db rows <collection-id-or-slug> [flags]",
				"List rows in a database collection.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 1 {
			fmt.Fprintln(stderr, "usage: metis db rows <collection-id-or-slug> [--filter <text>] [--sort <prop>] [--dir asc|desc] [--limit N] [--json]")
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		res, err := be.ListDatabaseRows(ctx, opts.Workspace, fs.Arg(0), filter, sortBy, sortDir, limit)
		if err != nil {
			fmt.Fprintf(stderr, "db rows error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, res)
		}
		for _, r := range res.Rows {
			keys := make([]string, 0, len(r.Values))
			for k := range r.Values {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			pairs := make([]string, 0, len(keys))
			for _, k := range keys {
				pairs = append(pairs, k+"="+r.Values[k])
			}
			fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", r.RowCode, r.Title, r.PageID, strings.Join(pairs, " "))
		}
		return 0

	case "add-row":
		fs := flag.NewFlagSet("db add-row", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var title string
		var rawProps stringSliceFlag
		bindCommonFlags(fs, &opts)
		fs.StringVar(&title, "title", "", "row title")
		fs.Var(&rawProps, "prop", "property assignment Name=Value (repeatable)")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis db add-row <collection-id-or-slug> [flags]",
				"Add a row to a database collection.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 1 {
			fmt.Fprintln(stderr, "usage: metis db add-row <collection-id-or-slug> --title <title> [--prop Name=Value]... [--json]")
			return 2
		}
		props, err := parsePropFlags(rawProps)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		row, err := be.AddDatabaseRow(ctx, opts.Workspace, fs.Arg(0), title, props)
		if err != nil {
			fmt.Fprintf(stderr, "db add-row error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, map[string]any{"row": row})
		}
		fmt.Fprintf(stdout, "created row code=%s id=%s title=%q\n", row.RowCode, row.PageID, row.Title)
		return 0

	case "update-row":
		fs := flag.NewFlagSet("db update-row", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var title string
		var rawProps stringSliceFlag
		bindCommonFlags(fs, &opts)
		fs.StringVar(&title, "title", "", "updated row title")
		fs.Var(&rawProps, "prop", "property assignment Name=Value (repeatable)")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis db update-row <collection-id-or-slug> <row-page-id-or-code> [flags]",
				"Update an existing row's title or property values.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 2 {
			fmt.Fprintln(stderr, "usage: metis db update-row <collection-id-or-slug> <row-page-id-or-code> [--title <title>] [--prop Name=Value]... [--json]")
			return 2
		}
		setFlags := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
		var titlePtr *string
		if setFlags["title"] {
			titlePtr = &title
		}
		props, err := parsePropFlags(rawProps)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if titlePtr == nil && len(props) == 0 {
			fmt.Fprintln(stderr, "error: provide at least one of --title or --prop")
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		row, err := be.UpdateDatabaseRow(ctx, opts.Workspace, fs.Arg(0), fs.Arg(1), titlePtr, props)
		if err != nil {
			fmt.Fprintf(stderr, "db update-row error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, map[string]any{"row": row})
		}
		fmt.Fprintf(stdout, "updated row id=%s code=%s title=%q\n", row.PageID, row.RowCode, row.Title)
		return 0

	case "export-csv":
		fs := flag.NewFlagSet("db export-csv", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var viewRef, outPath string
		bindCommonFlags(fs, &opts)
		fs.StringVar(&viewRef, "view", "", "view slug or ID (default collection view)")
		fs.StringVar(&outPath, "out", "", "output CSV file path (defaults to stdout)")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis db export-csv <collection-id-or-slug> [flags]",
				"Export a database collection view as RFC 4180 formula-safe CSV.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 1 {
			fmt.Fprintln(stderr, "usage: metis db export-csv <collection-id-or-slug> [--view <slug|id>] [--out <path>] [--json]")
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		data, filename, err := be.ExportCollectionCSV(ctx, opts.Workspace, fs.Arg(0), viewRef)
		if err != nil {
			fmt.Fprintf(stderr, "db export-csv error: %v\n", err)
			return 1
		}
		if strings.TrimSpace(outPath) != "" {
			// #nosec G703 -- user-supplied CLI --out path
			if err := os.WriteFile(strings.TrimSpace(outPath), data, 0o600); err != nil {
				fmt.Fprintf(stderr, "db export-csv write error: %v\n", err)
				return 1
			}
			if opts.JSON {
				return writeCLIJSON(stdout, map[string]any{"ok": true, "file": strings.TrimSpace(outPath), "filename": filename, "bytes": len(data)})
			}
			fmt.Fprintf(stdout, "exported %d bytes to %s\n", len(data), strings.TrimSpace(outPath))
			return 0
		}
		if opts.JSON {
			return writeCLIJSON(stdout, map[string]any{"filename": filename, "csv": string(data)})
		}
		if _, err := stdout.Write(data); err != nil {
			fmt.Fprintf(stderr, "db export-csv write error: %v\n", err)
			return 1
		}
		return 0

	case "import-csv":
		fs := flag.NewFlagSet("db import-csv", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var collRef, title, filePath string
		bindCommonFlags(fs, &opts)
		fs.StringVar(&collRef, "collection", "", "target collection ID or slug (creates a new collection when omitted)")
		fs.StringVar(&title, "name", "", "title for a newly created collection")
		fs.StringVar(&filePath, "file", "", "CSV file path or '-' for stdin")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis db import-csv [flags]",
				"Import CSV from a file or stdin into a new or existing database collection.")
		}
		if helpRequested(rest, fs, stdout) || helpWordRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		if strings.TrimSpace(filePath) == "" {
			fmt.Fprintln(stderr, "usage: metis db import-csv [--collection <id-or-slug>] [--name <collection-title>] --file <path|-> [--workspace <ws>] [--json]")
			return 2
		}
		const maxCSVCLIBytes int64 = 2 << 20
		csvData, err := readLimitedCLIFileOrStdin(strings.TrimSpace(filePath), stdin, maxCSVCLIBytes)
		if err != nil {
			fmt.Fprintf(stderr, "db import-csv read error: %v\n", err)
			return 1
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		res, err := be.ImportCollectionCSV(ctx, opts.Workspace, collRef, title, csvData)
		if err != nil {
			fmt.Fprintf(stderr, "db import-csv error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, res)
		}
		fmt.Fprintf(stdout, "imported %d rows into %s\n", res.ImportedRows, res.Collection.Name)
		return 0

	default:
		fmt.Fprintf(stderr, "unknown db subcommand %q (expected ls, rows, add-row, update-row, export-csv, import-csv)\n", sub)
		return 2
	}
}

func runComment(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: metis comment <ls|add> <page-id-or-slug> [flags]")
		return 2
	}
	if isHelpArg(args[0]) || (len(args) == 1 && args[0] == "help") {
		printCommentUsage(stdout)
		return 0
	}
	sub := args[0]
	rest := args[1:]
	ctx := context.Background()

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("comment ls", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		bindCommonFlags(fs, &opts)
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis comment ls <page-id-or-slug> [flags]",
				"List comment threads on a page.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 1 {
			fmt.Fprintln(stderr, "usage: metis comment ls <page-id-or-slug> [--json]")
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		res, err := be.ListComments(ctx, opts.Workspace, fs.Arg(0))
		if err != nil {
			fmt.Fprintf(stderr, "comment ls error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, res)
		}
		for _, th := range res.Threads {
			first := ""
			if len(th.Comments) > 0 {
				first = th.Comments[0].BodyText
			}
			fmt.Fprintf(stdout, "%s\t%s\t%s\n", th.ID, th.Status, first)
		}
		return 0

	case "add":
		fs := flag.NewFlagSet("comment add", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts cliOptions
		var body, blockID string
		var bodyStdin bool
		bindCommonFlags(fs, &opts)
		fs.StringVar(&body, "body", "", "comment text")
		fs.BoolVar(&bodyStdin, "body-stdin", false, "read comment text from stdin")
		fs.StringVar(&blockID, "block-id", "", "optional block ID to anchor comment")
		fs.Usage = func() {
			printCommandUsage(fs.Output(), fs, "metis comment add <page-id-or-slug> [flags]",
				"Add a comment thread, optionally anchored to a block.")
		}
		if helpRequested(rest, fs, stdout) {
			return 0
		}
		if err := fs.Parse(reorderFlags(rest, map[string]bool{"json": true, "body-stdin": true})); err != nil {
			return parseExit(err)
		}
		if fs.NArg() < 1 {
			fmt.Fprintln(stderr, "usage: metis comment add <page-id-or-slug> --body <text> [--block-id <id>] [--json]")
			return 2
		}
		if bodyStdin {
			b, err := io.ReadAll(io.LimitReader(stdin, 64*1024))
			if err != nil {
				fmt.Fprintf(stderr, "read stdin: %v\n", err)
				return 1
			}
			body = strings.TrimSpace(string(b))
		}
		if strings.TrimSpace(body) == "" {
			fmt.Fprintln(stderr, "error: --body or --body-stdin is required")
			return 2
		}
		be, err := openCLIBackend(ctx, opts, getenv)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer be.Close()
		th, err := be.AddComment(ctx, opts.Workspace, fs.Arg(0), blockID, body)
		if err != nil {
			fmt.Fprintf(stderr, "comment add error: %v\n", err)
			return 1
		}
		if opts.JSON {
			return writeCLIJSON(stdout, map[string]any{"thread": th})
		}
		fmt.Fprintf(stdout, "created comment thread id=%s status=%s\n", th.ID, th.Status)
		return 0

	default:
		fmt.Fprintf(stderr, "unknown comment subcommand %q (expected ls or add)\n", sub)
		return 2
	}
}

func defaultStdin() io.Reader { return os.Stdin }
