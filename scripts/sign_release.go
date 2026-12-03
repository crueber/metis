// Ed25519 release signer/verifier for the Metis release checksums: one signature over
// dist/SHA256SUMS covers every published artifact, because SHA256SUMS lists all of them.
// Standard library only, so the release jobs need no extra tooling or signing service.
//
// Signing is optional. scripts/release.sh signs dist/SHA256SUMS when RELEASE_SIGNING_KEY is set and
// publishes unsigned (with a warning) when it is not, so a tag release needs zero required secrets.
//
//	go run ./scripts/sign_release.go -genkey
//	RELEASE_SIGNING_KEY=<seed> go run ./scripts/sign_release.go -sign dist/SHA256SUMS -version v1.2.3
//	go run ./scripts/sign_release.go -verify dist/SHA256SUMS dist/SHA256SUMS.sig -pubkey <pub> -version v1.2.3
//
// Key format: base64 (std encoding) of the 32-byte ed25519 seed, or of the 64-byte private key.
// Signature format: base64 (std encoding) of the raw 64-byte ed25519 signature, one line, written
// to <file>.sig. When a version/tag is provided (via -version, RELEASE_VERSION, VERSION, or
// GITHUB_REF_NAME), the signature binds a domain-separated header containing that version.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	// KeyEnv names the secret holding the base64 ed25519 private seed (32 bytes) or key (64 bytes).
	KeyEnv = "RELEASE_SIGNING_KEY"
	// PubKeyEnv names the base64 ed25519 public key (32 bytes) used to verify a release.
	PubKeyEnv = "RELEASE_SIGNING_PUBKEY"
	// VersionEnv names the release tag/version metadata bound into the signature.
	VersionEnv = "RELEASE_VERSION"

	sigSuffix = ".sig"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}
}

// run is main without the process-global bits, so tests can drive every mode.
func run(args []string, stdout, stderr io.Writer, getenv func(string) string) error {
	fs := flag.NewFlagSet("sign_release", flag.ContinueOnError)
	fs.SetOutput(stderr)
	genKey := fs.Bool("genkey", false, "generate an ed25519 keypair and print the base64 seed and public key")
	signPath := fs.String("sign", "", "sign this file with RELEASE_SIGNING_KEY, writing <file>"+sigSuffix)
	verify := fs.Bool("verify", false, "verify <file> <sig> with -pubkey or "+PubKeyEnv)
	pubKey := fs.String("pubkey", "", "base64 ed25519 public key used by -verify")
	versionFlag := fs.String("version", "", "release tag/version metadata bound into the signature (defaults to "+VersionEnv+", VERSION, or GITHUB_REF_NAME)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage:")
		fmt.Fprintln(stderr, "  go run ./scripts/sign_release.go -genkey")
		fmt.Fprintf(stderr, "  %s=<base64 seed> go run ./scripts/sign_release.go -sign <file> [-version <tag>]\n", KeyEnv)
		fmt.Fprintln(stderr, "  go run ./scripts/sign_release.go -verify <file> <sig> -pubkey <base64> [-version <tag>]")
		fmt.Fprintln(stderr, "flags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(hoistValueFlags(args, "-pubkey", "--pubkey", "-version", "--version")); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	releaseVersion, err := resolveReleaseVersion(*versionFlag, getenv)
	if err != nil {
		return err
	}

	modes := 0
	for _, on := range []bool{*genKey, *signPath != "", *verify} {
		if on {
			modes++
		}
	}
	if modes != 1 {
		fs.Usage()
		return errors.New("exactly one of -genkey, -sign, or -verify is required")
	}

	switch {
	case *genKey:
		if fs.NArg() != 0 {
			return errors.New("-genkey takes no arguments")
		}
		seedB64, pubB64, err := generateKeypair()
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, "generated ed25519 release signing keypair")
		fmt.Fprintf(stdout, "%s=%s\n", KeyEnv, seedB64)
		fmt.Fprintf(stdout, "%s=%s\n", PubKeyEnv, pubB64)
		fmt.Fprintf(stderr, "store %s as a CI secret and %s as a public value; never commit the seed.\n", KeyEnv, PubKeyEnv)
		return nil

	case *signPath != "":
		if fs.NArg() != 0 {
			return fmt.Errorf("-sign takes one file path, got %d extra arguments", fs.NArg())
		}
		key, err := parsePrivateKey(getenvValue(getenv, KeyEnv))
		if err != nil {
			return err
		}
		sigPath, err := signFile(*signPath, key, releaseVersion)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "signed %s -> %s\n", *signPath, sigPath)
		if releaseVersion != "" {
			fmt.Fprintf(stdout, "%s=%s\n", VersionEnv, releaseVersion)
		}
		fmt.Fprintf(stdout, "%s=%s\n", PubKeyEnv, base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
		return nil

	default:
		if fs.NArg() != 2 {
			fs.Usage()
			return fmt.Errorf("-verify needs a file and a signature path, got %d arguments", fs.NArg())
		}
		pub, pubB64, err := resolveVerifyKey(*pubKey, getenv)
		if err != nil {
			return err
		}
		if err := verifyFile(fs.Arg(0), fs.Arg(1), pub, releaseVersion); err != nil {
			return err
		}
		if releaseVersion != "" {
			fmt.Fprintf(stdout, "verified %s with %s (%s=%s, %s=%s)\n", fs.Arg(0), fs.Arg(1), PubKeyEnv, pubB64, VersionEnv, releaseVersion)
		} else {
			fmt.Fprintf(stdout, "verified %s with %s (%s=%s)\n", fs.Arg(0), fs.Arg(1), PubKeyEnv, pubB64)
		}
		return nil
	}
}

// hoistValueFlags moves the named value flags ahead of positional arguments. Go's flag package
// stops parsing at the first positional, but the documented invocation is
// "-verify <file> <sig> -pubkey <key>", so a trailing -pubkey/-pubkey=<key> must still be read.
func hoistValueFlags(args []string, names ...string) []string {
	isName := func(arg string) bool {
		for _, name := range names {
			if arg == name {
				return true
			}
		}
		return false
	}
	flags := make([]string, 0, len(args))
	positional := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case isName(arg) && i+1 < len(args):
			flags = append(flags, arg, args[i+1])
			i++
		case strings.ContainsRune(arg, '='):
			name, _, _ := strings.Cut(arg, "=")
			if isName(name) {
				flags = append(flags, arg)
			} else {
				positional = append(positional, arg)
			}
		default:
			positional = append(positional, arg)
		}
	}
	return append(flags, positional...)
}

// generateKeypair returns the base64 seed and base64 public key of a fresh ed25519 keypair.
func generateKeypair() (seedB64, pubB64 string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate ed25519 keypair: %w", err)
	}
	return base64.StdEncoding.EncodeToString(priv.Seed()), base64.StdEncoding.EncodeToString(pub), nil
}

// parsePrivateKey accepts the base64 seed (32 bytes) or private key (64 bytes) form. A 64-byte key
// is normalized from its seed half, so a mismatched public half cannot produce a bogus signature.
func parsePrivateKey(encoded string) (ed25519.PrivateKey, error) {
	raw, err := decodeKey(encoded)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", KeyEnv, err)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize]), nil
	default:
		return nil, fmt.Errorf("%s must decode to a %d-byte seed or %d-byte private key, got %d bytes",
			KeyEnv, ed25519.SeedSize, ed25519.PrivateKeySize, len(raw))
	}
}

// parsePublicKey accepts the base64 raw 32-byte ed25519 public key.
func parsePublicKey(encoded string) (ed25519.PublicKey, error) {
	raw, err := decodeKey(encoded)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", PubKeyEnv, err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%s must decode to %d bytes, got %d", PubKeyEnv, ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

func decodeKey(encoded string) ([]byte, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, fmt.Errorf("is empty (generate one with -genkey)")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("is not valid base64: %w", err)
	}
	return raw, nil
}

// signFile writes base64(ed25519 signature over path's payload) to path.sig.
func signFile(path string, key ed25519.PrivateKey, version string) (string, error) {
	// #nosec G304 -- checksum path is supplied by the release operator
	msg, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	payload := buildSigningMessage(msg, version)
	sigPath := path + sigSuffix
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload))
	// #nosec G703 -- signature path is the operator-supplied checksum path plus .sig
	if err := os.WriteFile(sigPath, []byte(sig+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", sigPath, err)
	}
	return sigPath, nil
}

// verifyFile checks the base64 signature in sigPath over the payload for path and version.
func verifyFile(path, sigPath string, pub ed25519.PublicKey, version string) error {
	// #nosec G304 -- checksum path is supplied by the release operator
	msg, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	// #nosec G304 -- signature path is supplied by the release operator
	encoded, err := os.ReadFile(sigPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", sigPath, err)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil {
		return fmt.Errorf("%s is not valid base64: %w", sigPath, err)
	}
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("%s must decode to a %d-byte ed25519 signature, got %d bytes",
			sigPath, ed25519.SignatureSize, len(sig))
	}
	payload := buildSigningMessage(msg, version)
	if !ed25519.Verify(pub, payload, sig) {
		return fmt.Errorf("%s does not verify %s (wrong key, version mismatch, or file changed after signing)", sigPath, path)
	}
	return nil
}

func getenvValue(getenv func(string) string, key string) string {
	if getenv == nil {
		return ""
	}
	return getenv(key)
}

func resolveReleaseVersion(flagVersion string, getenv func(string) string) (string, error) {
	v := strings.TrimSpace(flagVersion)
	if v == "" {
		for _, envName := range []string{VersionEnv, "VERSION", "GITHUB_REF_NAME"} {
			if raw := strings.TrimSpace(getenvValue(getenv, envName)); raw != "" {
				v = raw
				break
			}
		}
	}
	if strings.ContainsAny(v, "\r\n\x00") {
		return "", fmt.Errorf("release version %q contains invalid control characters", v)
	}
	return v, nil
}

func buildSigningMessage(msg []byte, version string) []byte {
	if version == "" {
		return msg
	}
	sum := sha256.Sum256(msg)
	header := fmt.Sprintf("metis-release-v2\nversion=%s\nsha256=%x\n", version, sum)
	out := make([]byte, len(header)+len(msg))
	copy(out, header)
	copy(out[len(header):], msg)
	return out
}

// resolveVerifyKey picks the explicit verification public key from -pubkey or RELEASE_SIGNING_PUBKEY.
// It intentionally fails closed when neither is provided rather than deriving from RELEASE_SIGNING_KEY.
func resolveVerifyKey(flagPubKey string, getenv func(string) string) (ed25519.PublicKey, string, error) {
	if encoded := strings.TrimSpace(flagPubKey); encoded != "" {
		pub, err := parsePublicKey(encoded)
		return pub, encoded, err
	}
	if encoded := strings.TrimSpace(getenvValue(getenv, PubKeyEnv)); encoded != "" {
		pub, err := parsePublicKey(encoded)
		return pub, encoded, err
	}
	return nil, "", fmt.Errorf("no public key: pass -pubkey or set %s", PubKeyEnv)
}
