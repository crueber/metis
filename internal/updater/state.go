package updater

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultDailyInterval is the default interval between automatic background update checks.
const DefaultDailyInterval = 24 * time.Hour

// State persists the desktop updater's check history, snooze window, and preferences.
type State struct {
	LastCheckedAt     *time.Time   `json:"last_checked_at,omitempty"`
	LastCheck         *ReleaseInfo `json:"last_check,omitempty"`
	SnoozedUntil      *time.Time   `json:"snoozed_until,omitempty"`
	SnoozedVersion    string       `json:"snoozed_version,omitempty"`
	AutoCheckDisabled bool         `json:"auto_check_disabled,omitempty"`
}

// LoadState loads persisted updater state from path. A missing or empty file returns zero State and nil error.
func LoadState(path string) (State, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return State{}, errors.New("updater: empty state path")
	}
	clean := filepath.Clean(trimmed)
	if clean == "." || clean == string(filepath.Separator) {
		return State{}, fmt.Errorf("updater: invalid state path %q", path)
	}
	data, err := os.ReadFile(clean) // #nosec G304 -- state path is derived from configured DataDir
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return State{}, nil
		}
		return State{}, fmt.Errorf("updater: read state: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return State{}, nil
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, fmt.Errorf("updater: decode state: %w", err)
	}
	return st, nil
}

// SaveState atomically persists st to path with 0600 permissions.
func SaveState(path string, st State) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return errors.New("updater: empty state path")
	}
	clean := filepath.Clean(trimmed)
	if clean == "." || clean == string(filepath.Separator) {
		return fmt.Errorf("updater: invalid state path %q", path)
	}
	parent := filepath.Dir(clean)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("updater: create state directory: %w", err)
	}

	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("updater: encode state: %w", err)
	}
	raw = append(raw, '\n')

	tmp, err := os.CreateTemp(parent, ".updater_state_*.tmp")
	if err != nil {
		return fmt.Errorf("updater: create temp state file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("updater: chmod temp state file: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("updater: write temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("updater: close temp state file: %w", err)
	}
	if err := os.Rename(tmpName, clean); err != nil { // #nosec G703 -- clean is normalized from configured DataDir
		return fmt.Errorf("updater: replace state file: %w", err)
	}
	cleanup = false
	return nil
}

// RecomputeAvailability updates cached LastCheck.UpdateAvailable against currentVersion
// and clears stale SnoozedVersion/SnoozedUntil once currentVersion >= SnoozedVersion.
func RecomputeAvailability(st *State, currentVersion string) {
	if st == nil {
		return
	}
	cur := strings.TrimSpace(currentVersion)
	if st.LastCheck != nil {
		st.LastCheck.CurrentVersion = cur
		cmp, err := CompareVersion(st.LastCheck.TagName, cur)
		st.LastCheck.UpdateAvailable = err == nil && cmp > 0
	}
	if st.SnoozedVersion != "" {
		cmp, err := CompareVersion(cur, st.SnoozedVersion)
		if err == nil && cmp >= 0 {
			st.SnoozedVersion = ""
			st.SnoozedUntil = nil
		}
	}
}

// ShouldCheckDaily reports whether an automatic daily check is due at now.
func ShouldCheckDaily(st State, now time.Time, interval time.Duration) bool {
	if st.AutoCheckDisabled {
		return false
	}
	if interval <= 0 {
		interval = DefaultDailyInterval
	}
	if st.LastCheckedAt == nil {
		return true
	}
	return !now.Before(st.LastCheckedAt.Add(interval))
}

// NextDailyCheckAt returns the timestamp of the next scheduled daily check, or nil when disabled or never checked.
func NextDailyCheckAt(st State, interval time.Duration) *time.Time {
	if st.AutoCheckDisabled || st.LastCheckedAt == nil {
		return nil
	}
	if interval <= 0 {
		interval = DefaultDailyInterval
	}
	next := st.LastCheckedAt.Add(interval).UTC()
	return &next
}

// Snooze suppresses update notifications for version until max(lastCheckedAt+interval, now+interval).
func Snooze(st *State, version string, now time.Time, interval time.Duration) time.Time {
	if interval <= 0 {
		interval = DefaultDailyInterval
	}
	until := now.UTC().Add(interval)
	if st != nil && st.LastCheckedAt != nil {
		nextCheck := st.LastCheckedAt.UTC().Add(interval)
		if nextCheck.After(until) {
			until = nextCheck
		}
	}
	if st != nil {
		st.SnoozedVersion = strings.TrimSpace(version)
		u := until
		st.SnoozedUntil = &u
	}
	return until
}

// ShouldNotify reports whether st represents an un-snoozed update newer than currentVersion at now.
func ShouldNotify(st State, currentVersion string, now time.Time) bool {
	if st.LastCheck == nil || strings.TrimSpace(st.LastCheck.TagName) == "" {
		return false
	}
	cmp, err := CompareVersion(st.LastCheck.TagName, strings.TrimSpace(currentVersion))
	if err != nil || cmp <= 0 {
		return false
	}
	if st.SnoozedUntil != nil && now.Before(*st.SnoozedUntil) {
		if st.SnoozedVersion == "" || st.SnoozedVersion == st.LastCheck.TagName {
			return false
		}
	}
	return true
}
