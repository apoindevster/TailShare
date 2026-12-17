package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestLaunchAgent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := agentPath()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		action  string
		enabled bool
	}{{"install", false}, {"enable", true}, {"install", true}, {"disable", false}} {
		if _, err := service([]string{step.action}); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("/usr/bin/plutil", "-lint", path).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
		info, err := serviceStatus()
		if err != nil || !info.Installed || info.Enabled != step.enabled {
			t.Fatal(step.action, info, err)
		}
	}
	if !strings.Contains(agentText("/a & b/<tool>", true), "/a &amp; b/&lt;tool&gt;") {
		t.Fatal("unescaped executable")
	}
	if err := os.WriteFile(path, []byte("custom"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"install", "uninstall"} {
		if _, err := service([]string{action}); err == nil {
			t.Fatal("changed an unmanaged launch agent")
		}
	}
}
