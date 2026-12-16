//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/apoindevster/TailShare/cli/internal/share"
	"github.com/charmbracelet/x/ansi"
)

func TestCommands(t *testing.T) {
	q, asJSON, key, err := parse([]string{"share", "first", "second"})
	if err != nil || asJSON || key || q.Duration != 86400000 || len(q.Paths) != 2 || !filepath.IsAbs(q.Paths[0]) || q.Limit != 1 {
		t.Fatal("unexpected defaults", err)
	}
	q, asJSON, _, err = parse([]string{"share", "--name", "Live", "--max-uses", "0", "--json", "a", "--expires", "never"})
	if err != nil || !asJSON || q.Name != "Live" || q.Limit != 0 || q.Duration != 0 || q.Until != 0 {
		t.Fatal("unlimited policy", err)
	}
	_, _, key, err = parse([]string{"links", "id", "--key"})
	if err != nil || !key {
		t.Fatal("key output", err)
	}
	q, _, _, err = parse([]string{"extend", "id", "--by", "7d"})
	if err != nil || q.Duration != 7*86400000 || q.ID != "id" {
		t.Fatal("duration", err)
	}
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	_, absolute, err := parseTime(until.Format(time.RFC3339))
	if err != nil || absolute != until.UnixMilli() {
		t.Fatal("absolute time", err)
	}
	for _, args := range []string{"extend id", "extend id --by -1h", "share", "share file --expires 366d", "list file", "revoke", "links x y", "unknown"} {
		if _, _, _, err := parse(strings.Fields(args)); err == nil {
			t.Fatal("accepted", args)
		}
	}
}
func TestServiceLifecycle(t *testing.T) {
	d := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", d)
	t.Setenv("PATH", d)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.WriteFile(filepath.Join(d, "systemctl"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >>\"$XDG_CONFIG_HOME/calls\"\n"), 0700))
	for _, args := range [][]string{{"install"}, {"enable", "--now"}, {"disable", "--now"}, {"uninstall"}} {
		_, err := service(args)
		check(err)
	}
	b, err := os.ReadFile(filepath.Join(d, "calls"))
	check(err)
	if !strings.Contains(string(b), "--user --no-pager enable --now tailshare.service") || !strings.Contains(string(b), "disable --now tailshare.service") {
		t.Fatal("missing systemd actions")
	}
	path := filepath.Join(d, "systemd", "user", unit)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("left unit installed")
	}
	check(os.WriteFile(path, []byte("custom service"), 0600))
	for _, action := range []string{"install", "uninstall"} {
		if _, err := service([]string{action}); err == nil {
			t.Fatal("overwrote unmanaged unit")
		}
	}
	if !strings.Contains(serviceText("/path with %i/$var"), "ExecStart=\"/path with %%i/$$var\" daemon") {
		t.Fatal("unsafe unit quoting")
	}
}
func TestManagerNavigation(t *testing.T) {
	m := newUI(share.Paths{})
	m.online = true
	m.key("n")
	m.Update(directory{path: m.dir, files: []string{"Album/", "track.bin"}})
	m.key("space")
	m.key("down")
	m.key("space")
	m.key("c")
	if m.screen != "review" || len(m.selected) != 2 {
		t.Fatal("lost selection")
	}
	review := ansi.Strip(m.View().Content)
	if !strings.Contains(review, "Album") || !strings.Contains(review, "track.bin") || !strings.Contains(review, "future additions") {
		t.Fatal("missing review")
	}
	m.key("enter")
	if m.screen != "form" || m.form == nil || m.limit != "1" || m.expiry != "24h" {
		t.Fatal("missing policy form")
	}
	m.back()
	s := share.Summary{ID: "test", Name: "Album", State: "Ready", Sources: []share.Source{{Path: "Album"}}}
	m.Update(commandDone{action: "share", result: share.Result{Shares: []share.Summary{s}, Link: "https://share.example.org/#sensitive-link", Key: "sensitive-key"}})
	if view := m.View().Content; strings.Contains(view, "sensitive-") || !strings.Contains(view, "https://share.example.org/") {
		t.Fatal("show the public destination and mask the credentials")
	}
	m.Update(snapshot{revision: 0})
	if m.screen != "link" {
		t.Fatal("stale poll hid invitation")
	}
	m.key("v")
	if !strings.Contains(m.View().Content, "sensitive-link") || !strings.Contains(m.View().Content, "sensitive-key") {
		t.Fatal("reveal")
	}
	m.back()
	if m.link.Key != "" || m.link.Link != "" || m.reveal {
		t.Fatal("did not clear invitation")
	}
	m.key("r")
	if m.screen != "confirm" || m.busy {
		t.Fatal("revoked without confirmation")
	}
	m.key("n")
	if m.screen != "shares" {
		t.Fatal("cancel")
	}
	for _, size := range [][2]int{{80, 24}, {54, 20}, {120, 36}, {40, 12}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, screen := range []string{"shares", "daemon", "pick", "review", "transfers", "link", "confirm"} {
			m.screen = screen
			lines := strings.Split(m.View().Content, "\n")
			if len(lines) > m.h {
				t.Fatalf("%s too tall for %v", screen, size)
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > m.w {
					t.Fatalf("%s too wide for %v", screen, size)
				}
			}
		}
	}
	if strings.Contains(clean("a\x1b]52;c;fake\a"), "\x1b") {
		t.Fatal("unsafe terminal control")
	}
}
