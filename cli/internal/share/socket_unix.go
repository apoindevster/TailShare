//go:build linux || darwin

package share

import (
	"errors"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/tailscale/peercred"
)

func sameUser(c net.Conn) bool {
	cred, err := peercred.Get(c)
	if err != nil {
		return false
	}
	id, ok := cred.UserID()
	return ok && id == strconv.Itoa(os.Geteuid())
}
func dialLocal(p Paths) (net.Conn, error) {
	return net.DialTimeout("unix", p.socket(), time.Second)
}

func listenLocal(paths Paths) (net.Listener, error) {
	socket := paths.socket()
	// The database lock serializes startup, including stale socket removal.
	if fi, err := os.Lstat(socket); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("control socket path is occupied")
		}
		if c, err := net.DialTimeout("unix", socket, time.Second); err == nil {
			c.Close()
			return nil, errors.New("daemon already running")
		}
		if err = os.Remove(socket); err != nil {
			return nil, err
		}
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, err
	}

	if err := os.Chmod(socket, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
