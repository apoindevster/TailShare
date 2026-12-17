package main

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/apoindevster/TailShare/cli/internal/share"
)

func TestDriveNavigation(t *testing.T) {
	m := newUI(share.Paths{})
	m.screen = "pick"
	m.dir = `C:\`
	cmd := m.key("backspace")
	if cmd == nil || m.dir != "" {
		t.Fatal("missing volume list")
	}
	m.Update(directory{files: []string{"C:/", "D:/"}})
	m.key("down")
	m.key("space")
	if len(m.selected) != 0 {
		t.Fatal("selected an entire drive")
	}
	m.key("enter")
	if m.dir != `D:\` {
		t.Fatal("wrong volume")
	}
}

// Exercise the embedded COM script in an isolated, uniquely named task. The
// test never starts the task and the command cannot touch an existing install.
func TestWindowsTask(t *testing.T) {
	if os.Getenv("TAILSHARE_SERVICE_TEST") != "1" {
		t.Skip("opt-in test creates a temporary Task Scheduler entry")
	}
	script := strings.Replace(taskScript, "TailShare-$sid", "TailShare-test-"+rand.Text(), 1)
	if script == taskScript {
		t.Fatal("could not isolate test task")
	}
	run := func(action string) string {
		t.Helper()
		out, err := runTaskScript(script, action, false)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("install")
	t.Cleanup(func() { run("uninstall") })
	for _, step := range []struct {
		action  string
		enabled bool
	}{{"status", false}, {"enable", true}, {"disable", false}} {
		if step.action != "status" {
			run(step.action)
		}
		var info serviceInfo
		if err := json.Unmarshal([]byte(run("status")), &info); err != nil || !info.Installed || info.Running || info.Enabled != step.enabled {
			t.Fatal(step, info, err)
		}
	}
}
