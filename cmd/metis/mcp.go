package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os/signal"
	"strings"
	"syscall"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
)

type nopWriteCloser struct {
	io.Writer
}

func (nopWriteCloser) Close() error { return nil }

func runMCP(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dataDir, dbPath string
	var allowPrivate bool
	fs.StringVar(&dataDir, "data-dir", "", "local Metis data directory")
	fs.StringVar(&dbPath, "db", "", "local Metis SQLite database path")
	fs.BoolVar(&allowPrivate, "allow-private-network", true, "allow connecting to private/loopback federated hosts")
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis mcp [flags]",
			"Run an offline-first MCP server over stdio accessing local workspaces and connected hosted Metis servers.")
	}
	if helpRequested(args, fs, stdout) || helpWordRequested(args, fs, stdout) {
		return 0
	}
	if err := fs.Parse(reorderFlags(args, map[string]bool{"allow-private-network": true})); err != nil {
		return parseExit(err)
	}

	allowPrivateSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "allow-private-network" {
			allowPrivateSet = true
		}
	})

	resolvedDir, resolvedDB, err := resolveLocalPaths(cliOptions{DataDir: dataDir, DBPath: dbPath}, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "mcp config error: %v\n", err)
		return 1
	}

	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeStandalone
	cfg.DataDir = resolvedDir
	cfg.DBURL = resolvedDB
	cfg.Mailer = "noop"
	cfg.FederationAllowPrivateNetwork = true
	if allowPrivateSet {
		cfg.FederationAllowPrivateNetwork = allowPrivate
	} else if getenv != nil {
		if raw := strings.TrimSpace(getenv("METIS_FEDERATION_ALLOW_PRIVATE_NETWORK")); raw != "" {
			cfg.FederationAllowPrivateNetwork = parseEnvBool(raw)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// All MCP logs MUST target stderr so stdout stays strictly JSON-RPC.
	logger := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	application, err := app.NewStandaloneApp(ctx, cfg, app.Options{
		Build:       version,
		Commit:      commit,
		NoLock:      true,
		NoScheduler: true,
		Logger:      logger,
	})
	if err != nil {
		fmt.Fprintf(stderr, "mcp startup error: %v\n", err)
		return 1
	}
	defer func() { _ = application.Close(context.Background()) }()

	srv := application.Server()
	owner := application.OwnerPrincipal()
	if srv == nil || srv.MCPServer() == nil || owner == nil {
		fmt.Fprintln(stderr, "mcp startup error: missing server or owner principal")
		return 1
	}

	mcpCtx := auth.WithPrincipal(ctx, *owner)
	if err := srv.MCPServer().RunIO(mcpCtx, io.NopCloser(stdin), nopWriteCloser{Writer: stdout}); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
		fmt.Fprintf(stderr, "mcp runtime error: %v\n", err)
		return 1
	}
	return 0
}

func parseEnvBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
