//go:build linux

package share

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestWebURL(t *testing.T) {
	t.Setenv("TAILSHARE_WEB_URL", "")
	p := testPaths(t)
	assertURL := func(want string) {
		t.Helper()
		got, err := p.WebURL()
		check(t, err)
		if got != want {
			t.Fatal("wrong browser destination")
		}
	}
	assertURL(site)
	const custom = "https://share.example.org:8443/TailShare/"
	_, err := p.SaveWebURL(custom)
	check(t, err)
	assertURL(custom)
	fi, err := os.Stat(p.webURLFile())
	check(t, err)
	if fi.Mode().Perm() != 0600 {
		t.Fatal("unsafe permissions")
	}
	for _, raw := range []string{
		"", "share.example.org", "http://example.org", "javascript:alert(1)",
		"https://", "https://:8443/", "https://user:pass@example.org/",
		"https://example.org/?secret", "https://example.org/#secret", "https://example.org?",
		"https://example.org/#", "https://example.org\\@other.org", "https://example.org:65536",
		"https://example.org/\n", "https://example.org/\u202E", "https://example.org/" + strings.Repeat("a", maxWebURL),
	} {
		if _, err := p.SaveWebURL(raw); !errors.Is(err, errWebURL) {
			t.Fatal("accepted unsafe web URL or leaked the input through a parse error")
		}
		assertURL(custom)
	}
	_, err = p.SaveWebURL("https://docs.example.org")
	check(t, err)
	assertURL("https://docs.example.org/")
	check(t, p.ResetWebURL())
	check(t, p.ResetWebURL())
	assertURL(site)
	check(t, os.Symlink("missing", p.webURLFile()))
	if _, err := p.WebURL(); err == nil {
		t.Fatal("followed configuration symlink")
	}
}
