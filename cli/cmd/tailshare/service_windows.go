package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

//go:embed task_windows.ps1
var taskScript string

func task(action string, now bool) (string, error) {
	return runTaskScript(taskScript, action, now)
}

func runTaskScript(script, action string, now bool) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Never interpolate the executable path into PowerShell source.
	cmd := exec.CommandContext(ctx, filepath.Join(sys, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoLogo", "-NonInteractive", "-NoProfile", "-Command", script)
	cmd.Env = append(os.Environ(), "TAILSHARE_EXE="+exe, "TAILSHARE_ACTION="+action, fmt.Sprintf("TAILSHARE_NOW=%t", now))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("Task Scheduler: %w. %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func serviceStatus() (serviceInfo, error) {
	var info serviceInfo
	data, err := task("status", false)
	if err != nil {
		return info, err
	}
	if json.Unmarshal([]byte(data), &info) != nil {
		return info, errors.New("could not read Task Scheduler status")
	}
	return info, nil
}
func platformService(args []string) (string, error) { return task(args[0], len(args) == 2) }

// A task starts our console executable in its own window. Hide only that
// dedicated console, never the user's interactive CLI or terminal.
func hideTaskConsole() {
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow")
	if hwnd, _, _ := proc.Call(); hwnd != 0 {
		windows.NewLazySystemDLL("user32.dll").NewProc("ShowWindow").Call(hwnd, 0)
	}
}

func daemonOptions(args []string) bool {
	if len(args) == 1 && args[0] == "--background" {
		hideTaskConsole()
		return true
	}
	return len(args) == 0
}
