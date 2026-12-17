package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
