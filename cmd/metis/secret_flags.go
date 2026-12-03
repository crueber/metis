package main

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

const defaultSecretMaxBytes int64 = 64 * 1024

type secretInputSpec struct {
	Name        string
	RawFlag     string
	FileFlag    string
	StdinFlag   string
	RawValue    string
	FilePath    string
	FromStdin   bool
	EnvVars     []string
	MaxBytes    int64
	WarnRawFunc func(string) bool
}

// resolveSecretInput reads a sensitive CLI input from at most one explicit source
// (file, stdin, or raw flag with deprecation warning), falling back to environment variables.
func resolveSecretInput(spec secretInputSpec, stdin io.Reader, stderr io.Writer, getenv func(string) string) (string, error) {
	hasRaw := spec.RawValue != ""
	hasFile := strings.TrimSpace(spec.FilePath) != ""
	hasStdin := spec.FromStdin

	var active []string
	if hasRaw && spec.RawFlag != "" {
		active = append(active, spec.RawFlag)
	}
	if hasFile && spec.FileFlag != "" {
		active = append(active, spec.FileFlag)
	}
	if hasStdin && spec.StdinFlag != "" {
		active = append(active, spec.StdinFlag)
	}
	if len(active) > 1 {
		return "", fmt.Errorf("%s: specify at most one of %s", spec.Name, strings.Join(active, ", "))
	}

	maxBytes := spec.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultSecretMaxBytes
	}

	if hasFile {
		path := strings.TrimSpace(spec.FilePath)
		// #nosec G304 -- path is an operator-supplied secret file flag
		f, err := os.Open(path)
		if err != nil {
			return "", fmt.Errorf("read %s from %s: %w", spec.Name, path, err)
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		if err != nil {
			return "", fmt.Errorf("read %s from %s: %w", spec.Name, path, err)
		}
		if int64(len(raw)) > maxBytes {
			return "", fmt.Errorf("%s file %s exceeds maximum %d bytes", spec.Name, path, maxBytes)
		}
		val := strings.TrimRight(string(raw), "\r\n")
		if strings.TrimSpace(val) == "" {
			return "", fmt.Errorf("%s file %s is empty", spec.Name, path)
		}
		return val, nil
	}

	if hasStdin {
		if stdin == nil {
			return "", fmt.Errorf("%s: stdin is unavailable", spec.Name)
		}
		raw, err := io.ReadAll(io.LimitReader(stdin, maxBytes+1))
		if err != nil {
			return "", fmt.Errorf("read %s from stdin: %w", spec.Name, err)
		}
		if int64(len(raw)) > maxBytes {
			return "", fmt.Errorf("%s from stdin exceeds maximum %d bytes", spec.Name, maxBytes)
		}
		val := strings.TrimRight(string(raw), "\r\n")
		if strings.TrimSpace(val) == "" {
			return "", fmt.Errorf("%s from stdin is empty", spec.Name)
		}
		return val, nil
	}

	if hasRaw {
		warn := spec.WarnRawFunc == nil || spec.WarnRawFunc(spec.RawValue)
		if warn && stderr != nil {
			var prefs []string
			if spec.FileFlag != "" {
				prefs = append(prefs, spec.FileFlag)
			}
			if spec.StdinFlag != "" {
				prefs = append(prefs, spec.StdinFlag)
			}
			if len(spec.EnvVars) > 0 && spec.EnvVars[0] != "" {
				prefs = append(prefs, spec.EnvVars[0])
			}
			if len(prefs) > 0 {
				fmt.Fprintf(stderr, "warning: %s exposes %s in process arguments; prefer %s\n", spec.RawFlag, spec.Name, strings.Join(prefs, " / "))
			} else {
				fmt.Fprintf(stderr, "warning: %s exposes %s in process arguments\n", spec.RawFlag, spec.Name)
			}
		}
		return spec.RawValue, nil
	}

	if getenv != nil {
		for _, envName := range spec.EnvVars {
			if envName == "" {
				continue
			}
			if val := strings.TrimRight(getenv(envName), "\r\n"); strings.TrimSpace(val) != "" {
				return val, nil
			}
		}
	}
	return "", nil
}

func postgresURLHasPassword(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User == nil {
		return false
	}
	_, hasPass := u.User.Password()
	return hasPass
}
