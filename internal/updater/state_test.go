package updater

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadAndSaveState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "updater_state.json")

	// Missing file returns zero state without error.
	st, err := LoadState(path)
	if err != nil {
		t.Fatalf("LoadState missing: %v", err)
	}
	if st.LastCheckedAt != nil || st.LastCheck != nil || st.AutoCheckDisabled {
		t.Fatalf("expected zero state, got %+v", st)
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	until := now.Add(24 * time.Hour)
	want := State{
		LastCheckedAt: &now,
		LastCheck: &ReleaseInfo{
			TagName:         "v0.4.0",
			CurrentVersion:  "v0.3.0",
			UpdateAvailable: true,
		},
		SnoozedUntil:      &until,
		SnoozedVersion:    "v0.4.0",
		AutoCheckDisabled: true,
	}
	if err := SaveState(path, want); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat state file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %o, want 0600", info.Mode().Perm())
	}

	got, err := LoadState(path)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got.LastCheck == nil || got.LastCheck.TagName != "v0.4.0" || !got.AutoCheckDisabled || got.SnoozedVersion != "v0.4.0" {
		t.Fatalf("loaded state mismatch: %+v", got)
	}
	if got.LastCheckedAt == nil || !got.LastCheckedAt.Equal(now) {
		t.Fatalf("LastCheckedAt = %v, want %v", got.LastCheckedAt, now)
	}
	if got.SnoozedUntil == nil || !got.SnoozedUntil.Equal(until) {
		t.Fatalf("SnoozedUntil = %v, want %v", got.SnoozedUntil, until)
	}

	// Corrupt JSON returns explicit error.
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(path); err == nil {
		t.Fatal("expected error for corrupt JSON state")
	}
}

func TestRecomputeAvailabilityAndSnoozeCleanup(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	until := now.Add(24 * time.Hour)
	st := State{
		LastCheckedAt: &now,
		LastCheck: &ReleaseInfo{
			TagName:         "v0.4.0",
			CurrentVersion:  "v0.3.0",
			UpdateAvailable: true,
		},
		SnoozedUntil:   &until,
		SnoozedVersion: "v0.4.0",
	}

	// After upgrading to v0.4.0, cached availability and snooze for v0.4.0 must clear.
	RecomputeAvailability(&st, "v0.4.0")
	if st.LastCheck.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=false after upgrading to v0.4.0")
	}
	if st.LastCheck.CurrentVersion != "v0.4.0" {
		t.Fatalf("CurrentVersion = %q, want v0.4.0", st.LastCheck.CurrentVersion)
	}
	if st.SnoozedVersion != "" || st.SnoozedUntil != nil {
		t.Fatalf("expected stale snooze cleared, got version=%q until=%v", st.SnoozedVersion, st.SnoozedUntil)
	}

	// Upgrading even higher also keeps UpdateAvailable=false and clears older snooze.
	st.LastCheck.UpdateAvailable = true
	st.SnoozedVersion = "v0.4.0"
	st.SnoozedUntil = &until
	RecomputeAvailability(&st, "v0.5.0")
	if st.LastCheck.UpdateAvailable || st.SnoozedVersion != "" || st.SnoozedUntil != nil {
		t.Fatalf("expected v0.5.0 to clear availability & snooze: %+v", st)
	}

	// Invalid tag forces UpdateAvailable=false.
	st.LastCheck.TagName = "not-a-semver"
	st.LastCheck.UpdateAvailable = true
	RecomputeAvailability(&st, "v0.3.0")
	if st.LastCheck.UpdateAvailable {
		t.Fatalf("expected invalid tag to recompute UpdateAvailable=false")
	}
}

func TestShouldCheckDailyAndNextDailyCheckAt(t *testing.T) {
	base := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

	// Never checked -> due immediately.
	if !ShouldCheckDaily(State{}, base, 0) {
		t.Fatal("expected ShouldCheckDaily=true when never checked")
	}
	if NextDailyCheckAt(State{}, 0) != nil {
		t.Fatal("expected nil NextDailyCheckAt when never checked")
	}

	st := State{LastCheckedAt: &base}
	if ShouldCheckDaily(st, base.Add(23*time.Hour+59*time.Minute), 0) {
		t.Fatal("expected ShouldCheckDaily=false before 24h")
	}
	if !ShouldCheckDaily(st, base.Add(24*time.Hour), 0) {
		t.Fatal("expected ShouldCheckDaily=true at 24h")
	}
	next := NextDailyCheckAt(st, 0)
	if next == nil || !next.Equal(base.Add(DefaultDailyInterval)) {
		t.Fatalf("NextDailyCheckAt = %v, want %v", next, base.Add(DefaultDailyInterval))
	}

	st.AutoCheckDisabled = true
	if ShouldCheckDaily(st, base.Add(48*time.Hour), 0) {
		t.Fatal("expected ShouldCheckDaily=false when AutoCheckDisabled=true")
	}
	if NextDailyCheckAt(st, 0) != nil {
		t.Fatal("expected nil NextDailyCheckAt when AutoCheckDisabled=true")
	}
}

func TestSnoozeAndShouldNotify(t *testing.T) {
	checkedAt := time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)
	now := checkedAt.Add(2 * time.Hour)
	st := State{
		LastCheckedAt: &checkedAt,
		LastCheck: &ReleaseInfo{
			TagName:         "v0.4.0",
			CurrentVersion:  "v0.3.0",
			UpdateAvailable: true,
		},
	}

	if !ShouldNotify(st, "v0.3.0", now) {
		t.Fatal("expected ShouldNotify=true before snooze")
	}

	// Snooze uses max(lastCheckedAt+interval, now+interval) => now + 24h here.
	until := Snooze(&st, "v0.4.0", now, DefaultDailyInterval)
	wantUntil := now.Add(DefaultDailyInterval)
	if !until.Equal(wantUntil) {
		t.Fatalf("Snooze until = %v, want %v", until, wantUntil)
	}
	if ShouldNotify(st, "v0.3.0", now.Add(12*time.Hour)) {
		t.Fatal("expected ShouldNotify=false during active snooze")
	}
	if !ShouldNotify(st, "v0.3.0", wantUntil) {
		t.Fatal("expected ShouldNotify=true once snooze expires")
	}

	// Newer version bypasses snooze for v0.4.0.
	st.LastCheck.TagName = "v0.5.0"
	if !ShouldNotify(st, "v0.3.0", now.Add(time.Hour)) {
		t.Fatal("expected ShouldNotify=true for newer version v0.5.0 despite v0.4.0 snooze")
	}

	// Already running v0.5.0 never notifies.
	if ShouldNotify(st, "v0.5.0", now.Add(time.Hour)) {
		t.Fatal("expected ShouldNotify=false when already running target version")
	}
}
