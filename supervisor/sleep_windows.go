//go:build windows

package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modPowrProf = windows.NewLazySystemDLL("powrprof.dll")

	procGetLastInputInfo = modUser32.NewProc("GetLastInputInfo")
	procGetTickCount64   = modKernel32.NewProc("GetTickCount64")
	procSetSuspendState  = modPowrProf.NewProc("SetSuspendState")
)

const defaultAutoSleepIdleWait = 10 * time.Second

type lastInputInfo struct {
	cbSize uint32
	dwTime uint32
}

// isTargetDevProcess returns true only for Antigravity / Antigravity IDE or VS Code executables.
func isTargetDevProcess(exeName string) bool {
	trimmed := strings.TrimSpace(exeName)
	if trimmed == "" {
		return false
	}
	base := strings.ToLower(strings.TrimSpace(filepath.Base(trimmed)))
	if strings.Contains(base, "antigravity") {
		return true
	}
	return base == "code.exe" || base == "code - insiders.exe"
}

// FindBlockedDevProcess scans all running OS processes via CreateToolhelp32Snapshot
// and returns the executable name if Antigravity / Antigravity IDE or VS Code is running.
func FindBlockedDevProcess() string {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil || snap == windows.InvalidHandle {
		return ""
	}
	defer windows.CloseHandle(snap)

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))

	if err := windows.Process32First(snap, &pe); err != nil {
		return ""
	}
	for {
		exeName := windows.UTF16ToString(pe.ExeFile[:])
		if isTargetDevProcess(exeName) {
			return exeName
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return ""
}

// GetSystemIdleDuration returns elapsed duration since the last mouse or keyboard input.
func GetSystemIdleDuration() (time.Duration, error) {
	var li lastInputInfo
	li.cbSize = uint32(unsafe.Sizeof(li))

	ret, _, callErr := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&li)))
	if ret == 0 {
		return 0, fmt.Errorf("GetLastInputInfo failed: %w", callErr)
	}
	tick64, _, _ := procGetTickCount64.Call()
	elapsedMs := uint32(tick64) - li.dwTime
	return time.Duration(elapsedMs) * time.Millisecond, nil
}

// SuspendSystem puts Windows into Sleep mode while keeping wake timers enabled (disableWakeEvent=0).
func SuspendSystem() error {
	ret, _, callErr := procSetSuspendState.Call(0, 0, 0)
	if ret == 0 {
		return fmt.Errorf("SetSuspendState failed: %w", callErr)
	}
	return nil
}

// AutoSleepDeps injects dependencies so Smart Auto-Sleep decision logic can be unit tested cleanly.
type AutoSleepDeps struct {
	FindBlockedProc func() string
	GetIdle         func() (time.Duration, error)
	SleepWait       func(time.Duration)
	Suspend         func() error
	IdleWindow      time.Duration
}

// DefaultAutoSleepDeps returns the production Win32 dependencies for Smart Auto-Sleep.
func DefaultAutoSleepDeps() AutoSleepDeps {
	return AutoSleepDeps{
		FindBlockedProc: FindBlockedDevProcess,
		GetIdle:         GetSystemIdleDuration,
		SleepWait:       time.Sleep,
		Suspend:         SuspendSystem,
		IdleWindow:      defaultAutoSleepIdleWait,
	}
}

// ShouldAttemptAutoSleep gates Smart Auto-Sleep strictly on exitCode == 0 and neither --no-sleep nor --dry-run.
func ShouldAttemptAutoSleep(exitCode int, noSleep bool, dryRun bool) bool {
	return exitCode == 0 && !noSleep && !dryRun
}

// RunAutoSleep enforces the dual condition (no Antigravity/VS Code process AND >= 10s mouse/keyboard idle) before sleeping.
func RunAutoSleep(deps AutoSleepDeps, logf func(string, ...any)) (bool, string) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	idleWindow := deps.IdleWindow
	if idleWindow <= 0 {
		idleWindow = defaultAutoSleepIdleWait
	}

	if proc := deps.FindBlockedProc(); proc != "" {
		logf("[Auto-Sleep] Skipping sleep because target app is running: %s", proc)
		return false, proc
	}

	logf("[Auto-Sleep] No target dev apps running. Waiting %s to monitor mouse/keyboard input...", idleWindow)
	deps.SleepWait(idleWindow)

	idleDur, err := deps.GetIdle()
	if err != nil {
		logf("[Auto-Sleep] Aborting sleep: failed to query input idle duration (%v).", err)
		return false, "idle-query-error"
	}
	if idleDur < idleWindow {
		logf("[Auto-Sleep] Aborting sleep: user mouse/keyboard input detected during wait (idle=%s < %s).",
			idleDur.Round(time.Millisecond), idleWindow)
		return false, "user-input-detected"
	}

	if proc := deps.FindBlockedProc(); proc != "" {
		logf("[Auto-Sleep] Aborting sleep: target app started during wait: %s", proc)
		return false, proc
	}

	logf("[Auto-Sleep] System completely idle -> Putting machine to Sleep...")
	if err := deps.Suspend(); err != nil {
		logf("[Auto-Sleep] Failed to enter Sleep mode: %v", err)
		return false, "suspend-error"
	}
	return true, "slept"
}
