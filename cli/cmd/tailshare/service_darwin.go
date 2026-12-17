package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const agentLabel = "io.github.apoindevster.tailshare"
const agentMarker = "<!-- TailShare managed user agent -->"

func agentPath() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", agentLabel+".plist"), err
}

func launch(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("launchctl: %w. %s", err, strings.TrimSpace(string(b)))
	}
	return string(b), nil
}
func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func serviceStatus() (serviceInfo, error) {
	path, err := agentPath()
	if err != nil {
		return serviceInfo{}, err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return serviceInfo{}, nil
	}
	if err != nil {
		return serviceInfo{}, err
	}
	if !bytes.Contains(data, []byte(agentMarker)) {
		return serviceInfo{}, errors.New("unmanaged launch agent at TailShare path")
	}
	text, _ := launch("print", domain()+"/"+agentLabel)
	return serviceInfo{Installed: true, Running: strings.Contains(text, "state = running"), Enabled: bytes.Contains(data, []byte("<key>RunAtLoad</key><true/>"))}, nil
}
func agentText(exe string, enabled bool) string {
	var escaped bytes.Buffer
	xml.EscapeText(&escaped, []byte(exe))
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
%s
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>daemon</string></array>
<key>RunAtLoad</key><%t/>
<key>ProcessType</key><string>Background</string>
<key>Umask</key><integer>63</integer>
</dict></plist>
`, agentMarker, agentLabel, escaped.String(), enabled)
}
func saveAgent(path string, enabled bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tailshare-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(agentText(exe, enabled))
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func platformService(args []string) (string, error) {
	path, err := agentPath()
	if err != nil {
		return "", err
	}
	info, err := serviceStatus()
	if err != nil {
		return "", err
	}
	action := args[0]
	if action == "install" {
		if err := saveAgent(path, info.Enabled); err != nil {
			return "", err
		}
		return "Installed user agent. Run tailshare service enable --now to start it at login.", nil
	}
	if !info.Installed {
		return "", errors.New("run tailshare service install first")
	}
	// Write the next login policy independently of the currently loaded job.
	if action == "enable" || action == "disable" {
		if err := saveAgent(path, action == "enable"); err != nil {
			return "", err
		}
		if len(args) == 1 {
			return "Login policy updated.", nil
		}
		if action == "enable" {
			action = "start"
		} else {
			action = "stop"
		}
	}
	target := domain() + "/" + agentLabel
	_, lookup := launch("print", target)
	loaded := lookup == nil
	if action == "stop" || action == "restart" || action == "uninstall" {
		if loaded {
			if _, err := launch("bootout", target); err != nil {
				return "", err
			}
		}
		if action == "uninstall" {
			return "Removed user agent.", os.Remove(path)
		}
		if action == "stop" {
			return "Service stopped.", nil
		}
		loaded = false
	}
	if !loaded {
		if _, err := launch("bootstrap", domain(), path); err != nil {
			return "", err
		}
	}
	if _, err := launch("kickstart", target); err != nil {
		return "", err
	}
	return "Service started.", nil
}
