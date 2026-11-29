package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestIsWithinCircadianWindow(t *testing.T) {
	loc := time.Local
	cases := []struct {
		hour int
		min  int
		want bool
	}{
		{0, 15, false},
		{6, 59, false},
		{7, 0, true},
		{12, 30, true},
		{22, 30, true},
		{22, 31, false},
		{23, 55, false},
	}

	for _, tc := range cases {
		tm := time.Date(2026, 11, 27, tc.hour, tc.min, 0, 0, loc)
		got := IsWithinCircadianWindow(tm)
		if got != tc.want {
			t.Errorf("IsWithinCircadianWindow(%02d:%02d) = %v, want %v", tc.hour, tc.min, got, tc.want)
		}
	}
}

func TestAcquireAccountMutex(t *testing.T) {
	testAccount := "unit_test_mutex_acc"

	m1, ok1, err1 := AcquireAccountMutex(testAccount)
	if err1 != nil {
		t.Fatalf("first AcquireAccountMutex returned error: %v", err1)
	}
	if !ok1 || m1 == nil {
		t.Fatalf("expected first mutex acquire to succeed")
	}

	// Second acquire while first is held must fail cleanly (equivalent to exit 11)
	m2, ok2, err2 := AcquireAccountMutex(testAccount)
	if err2 != nil {
		t.Fatalf("second AcquireAccountMutex returned unexpected error: %v", err2)
	}
	if ok2 || m2 != nil {
		if m2 != nil {
			m2.Release()
		}
		m1.Release()
		t.Fatalf("expected second acquire to fail while mutex is held")
	}

	// After Release(), acquiring again must succeed
	m1.Release()
	m3, ok3, err3 := AcquireAccountMutex(testAccount)
	if err3 != nil || !ok3 || m3 == nil {
		t.Fatalf("expected re-acquire after Release() to succeed, got ok=%v err=%v", ok3, err3)
	}
	m3.Release()
}

func TestShouldAttemptAutoSleep(t *testing.T) {
	cases := []struct {
		name     string
		exitCode int
		noSleep  bool
		dryRun   bool
		want     bool
	}{
		{"exit0_enabled", 0, false, false, true},
		{"exit0_no_sleep", 0, true, false, false},
		{"exit0_dry_run", 0, false, true, false},
		{"exit1_error", 1, false, false, false},
		{"exit10_circadian", 10, false, false, false},
		{"exit11_mutex", 11, false, false, false},
		{"exit20_cooldown", 20, false, false, false},
		{"exit30_timeout", 30, false, false, false},
	}
	for _, tc := range cases {
		got := ShouldAttemptAutoSleep(tc.exitCode, tc.noSleep, tc.dryRun)
		if got != tc.want {
			t.Errorf("%s: ShouldAttemptAutoSleep(%d, %v, %v) = %v, want %v",
				tc.name, tc.exitCode, tc.noSleep, tc.dryRun, got, tc.want)
		}
	}
}

func TestRunAutoSleep_SkipsWhenTargetAppRunning(t *testing.T) {
	waited := false
	suspended := false
	var logs []string
	logf := func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	deps := AutoSleepDeps{
		FindBlockedProc: func() string {
			return "Antigravity.exe"
		},
		GetIdle: func() (time.Duration, error) {
			return 30 * time.Second, nil
		},
		SleepWait: func(time.Duration) {
			waited = true
		},
		Suspend: func() error {
			suspended = true
			return nil
		},
		IdleWindow: 10 * time.Second,
	}

	slept, reason := RunAutoSleep(deps, logf)
	if slept {
		t.Fatalf("expected slept=false when target app is running")
	}
	if reason != "Antigravity.exe" {
		t.Fatalf("expected reason Antigravity.exe, got %q", reason)
	}
	if len(logs) == 0 || !strings.Contains(logs[0], "[Auto-Sleep] Skipping sleep because target app is running: Antigravity.exe") {
		t.Fatalf("expected exact skip log, got %v", logs)
	}
	if waited {
		t.Fatalf("SleepWait must not be called when target app is running")
	}
	if suspended {
		t.Fatalf("Suspend must not be called when target app is running")
	}
}

func TestRunAutoSleep_AbortsOnInputDuringWait(t *testing.T) {
	waited := false
	suspended := false
	deps := AutoSleepDeps{
		FindBlockedProc: func() string {
			return ""
		},
		GetIdle: func() (time.Duration, error) {
			return 2500 * time.Millisecond, nil
		},
		SleepWait: func(d time.Duration) {
			if d != 10*time.Second {
				t.Errorf("expected 10s wait, got %v", d)
			}
			waited = true
		},
		Suspend: func() error {
			suspended = true
			return nil
		},
		IdleWindow: 10 * time.Second,
	}

	slept, reason := RunAutoSleep(deps, nil)
	if slept || reason != "user-input-detected" {
		t.Fatalf("expected abort due to user input, got slept=%v reason=%q", slept, reason)
	}
	if !waited {
		t.Fatalf("expected SleepWait to be called")
	}
	if suspended {
		t.Fatalf("Suspend must not be called when mouse/keyboard input occurred during wait")
	}
}

func TestRunAutoSleep_AbortsWhenTargetAppStartsDuringWait(t *testing.T) {
	calls := 0
	suspended := false
	deps := AutoSleepDeps{
		FindBlockedProc: func() string {
			calls++
			if calls == 1 {
				return ""
			}
			return "Code.exe"
		},
		GetIdle: func() (time.Duration, error) {
			return 12 * time.Second, nil
		},
		SleepWait: func(time.Duration) {},
		Suspend: func() error {
			suspended = true
			return nil
		},
		IdleWindow: 10 * time.Second,
	}

	slept, reason := RunAutoSleep(deps, nil)
	if slept || reason != "Code.exe" {
		t.Fatalf("expected abort due to post-wait Code.exe, got slept=%v reason=%q", slept, reason)
	}
	if suspended {
		t.Fatalf("Suspend must not be called when second process check finds Code.exe")
	}
}

func TestRunAutoSleep_SuspendsWhenIdleAndNoTargetApp(t *testing.T) {
	var waitedDur time.Duration
	suspendCalls := 0
	deps := AutoSleepDeps{
		FindBlockedProc: func() string {
			return ""
		},
		GetIdle: func() (time.Duration, error) {
			return 10*time.Second + 150*time.Millisecond, nil
		},
		SleepWait: func(d time.Duration) {
			waitedDur = d
		},
		Suspend: func() error {
			suspendCalls++
			return nil
		},
		IdleWindow: 10 * time.Second,
	}

	slept, reason := RunAutoSleep(deps, nil)
	if !slept || reason != "slept" {
		t.Fatalf("expected slept=true reason=slept, got slept=%v reason=%q", slept, reason)
	}
	if waitedDur != 10*time.Second {
		t.Fatalf("expected 10s wait, got %v", waitedDur)
	}
	if suspendCalls != 1 {
		t.Fatalf("expected 1 Suspend call, got %d", suspendCalls)
	}

	// Verify Suspend error is handled cleanly
	deps.Suspend = func() error { return errors.New("access denied") }
	slept2, reason2 := RunAutoSleep(deps, nil)
	if slept2 || reason2 != "suspend-error" {
		t.Fatalf("expected suspend-error, got slept=%v reason=%q", slept2, reason2)
	}
}

func TestIsTargetDevProcess(t *testing.T) {
	cases := []struct {
		exe  string
		want bool
	}{
		{"Antigravity.exe", true},
		{"antigravity.exe", true},
		{"antigravity-ide.exe", true},
		{"Code.exe", true},
		{"code.exe", true},
		{"Code - Insiders.exe", true},
		{"code - insiders.exe", true},
		{"Gemini.exe", false},
		{"msedge.exe", false},
		{"WindowsTerminal.exe", false},
		{"explorer.exe", false},
		{"", false},
		{"   ", false},
	}
	for _, tc := range cases {
		if got := isTargetDevProcess(tc.exe); got != tc.want {
			t.Errorf("isTargetDevProcess(%q) = %v, want %v", tc.exe, got, tc.want)
		}
	}
}
