//go:build linux

package share

import (
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"
)

const site = "https://apoindevster.github.io/TailShare/"
const maxWebURL = 2048

var errWebURL = errors.New("use an HTTPS TailShare URL without credentials, a query or a fragment")

// Never echo a rejected value. It might be an entire invitation pasted
// instead of the public address of the receiver app.
func validateWebURL(raw string) (string, error) {
	if len(raw) > maxWebURL || strings.ContainsAny(raw, "?#\\") ||
		strings.IndexFunc(raw, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
		}) >= 0 {
		return "", errWebURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return "", errWebURL
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", errWebURL
		}
	}
	if u.Path == "" {
		u.Path = "/"
	}
	base := u.String()
	if len(base) > maxWebURL {
		return "", errWebURL
	}
	return base, nil
}

func (p Paths) webURLFile() string { return filepath.Join(p.Config, "web-url") }

// Resolve the destination in the calling CLI or TUI. A systemd user service
// doesn't inherit shell overrides, and building a link requires no restart.
func (p Paths) WebURL() (string, error) {
	if raw := os.Getenv("TAILSHARE_WEB_URL"); raw != "" {
		return validateWebURL(raw)
	}
	f, err := os.OpenFile(p.webURLFile(), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		return site, nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := privateDir(p.Config); err != nil {
		return "", err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0022 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", errors.New("unsafe TailShare web-url file")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxWebURL+2))
	if err != nil {
		return "", err
	}
	return validateWebURL(strings.TrimSuffix(string(b), "\n"))
}

func (p Paths) SaveWebURL(raw string) (string, error) {
	base, err := validateWebURL(raw)
	if err != nil {
		return "", err
	}
	if err := privateDir(p.Config); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(p.Config, ".web-url-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(base + "\n")
	if closeErr := f.Close(); err != nil {
		return "", err
	} else if closeErr != nil {
		return "", closeErr
	}
	return base, os.Rename(f.Name(), p.webURLFile())
}

func (p Paths) ResetWebURL() error {
	if err := privateDir(p.Config); err != nil {
		return err
	}
	err := syscall.Unlink(p.webURLFile())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
