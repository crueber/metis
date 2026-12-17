package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/updater"
)

type updateRunnerOpts struct {
	apiBaseURL       string
	exePath          string
	goos             string
	goarch           string
	allowLoopbackFor bool
	managedBy        string
}

func runUpdate(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return runUpdateWithOptions(args, stdout, stderr, getenv, updateRunnerOpts{})
}

func runUpdateWithOptions(args []string, stdout, stderr io.Writer, getenv func(string) string, testOpts updateRunnerOpts) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	checkOnly := fs.Bool("check", false, "check for a newer signed release without installing")
	targetTag := fs.String("version", "", "install a specific release tag (default latest)")
	pubKey := fs.String("pubkey", "", "override base64 Ed25519 release signing public key (or set "+updater.PubKeyEnv+")")
	allowDowngrade := fs.Bool("allow-downgrade", false, "allow installing a release older than or equal to the current version")
	yesFlag := fs.Bool("yes", false, "confirm installation without prompting")
	yFlag := fs.Bool("y", false, "alias for --yes")
	jsonOut := fs.Bool("json", false, "output JSON")
	fs.Usage = func() {
		printCommandUsage(fs.Output(), fs, "metis update [--check] [--version <tag>] [--pubkey <base64>] [--allow-downgrade] [--yes] [--json]",
			"Check GitHub Releases (crueber/metis) for a signed update and optionally verify and apply it atomically.\nNever runs automatically; only executes when explicitly invoked.")
	}

	if helpRequested(args, fs, stdout) || helpWordRequested(args, fs, stdout) {
		return 0
	}
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "update: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	_ = *yesFlag || *yFlag

	managedBy := strings.TrimSpace(testOpts.managedBy)
	if managedBy == "" && testOpts.apiBaseURL == "" {
		managedBy = updater.ManagedByForProcess()
	}
	if managedBy != "" {
		msg := fmt.Sprintf("Updates for this installation are managed by %s.", managedBy)
		if *jsonOut {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(map[string]any{
				"managed_by": managedBy,
				"error":      msg,
			})
		} else {
			fmt.Fprintln(stderr, msg)
		}
		return 1
	}

	exePath := testOpts.exePath
	if exePath == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			fmt.Fprintf(stderr, "update error: locate current executable: %v\n", err)
			return 1
		}
	}
	updater.CleanupStaleBackup(exePath)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	opts := updater.Options{
		APIBaseURL:       testOpts.apiBaseURL,
		CurrentVersion:   version,
		Kind:             updater.KindCLI,
		GOOS:             testOpts.goos,
		GOARCH:           testOpts.goarch,
		PubKeyOverride:   *pubKey,
		Getenv:           getenv,
		AllowLoopbackFor: testOpts.allowLoopbackFor,
	}

	info, err := updater.Check(ctx, opts, *targetTag)
	if err != nil {
		fmt.Fprintf(stderr, "update check failed: %v\n", err)
		return 1
	}

	if *checkOnly {
		if *jsonOut {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(info)
			return 0
		}
		fmt.Fprintf(stdout, "Current version: %s\n", info.CurrentVersion)
		fmt.Fprintf(stdout, "Latest release:  %s\n", info.TagName)
		fmt.Fprintf(stdout, "Asset:           %s (%d bytes)\n", info.AssetName, info.AssetSize)
		fmt.Fprintf(stdout, "Signing key:     %t\n", info.SigningKeyConfigured)
		if info.UpdateAvailable {
			fmt.Fprintf(stdout, "Status:          update available (%s -> %s)\n", info.CurrentVersion, info.TagName)
		} else {
			fmt.Fprintln(stdout, "Status:          up to date")
		}
		return 0
	}

	if !info.UpdateAvailable && !*allowDowngrade && *targetTag == "" {
		if *jsonOut {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(map[string]any{
				"updated":         false,
				"current_version": info.CurrentVersion,
				"latest_version":  info.TagName,
				"message":         "already up to date",
			})
			return 0
		}
		fmt.Fprintf(stdout, "metis is already up to date (%s)\n", info.CurrentVersion)
		return 0
	}

	res, err := updater.Apply(ctx, opts, info, exePath, *allowDowngrade)
	if err != nil {
		fmt.Fprintf(stderr, "update install failed: %v\n", err)
		return 1
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0
	}
	fmt.Fprintf(stdout, "Updated metis from %s to %s at %s\n", res.PreviousVersion, res.NewVersion, res.TargetPath)
	return 0
}
