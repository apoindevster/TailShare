//go:build linux

package share

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

func sameUser(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	var allowed bool
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		allowed = err == nil && cred.Uid == uint32(os.Geteuid())
	})
	return err == nil && allowed
}

func Run(ctx context.Context, paths Paths) error { return run(ctx, paths, native) }
func run(ctx context.Context, paths Paths, n network) error {
	m, err := newManager(paths, n)
	if err != nil {
		return err
	}
	defer m.close()
	socket := paths.socket()
	// The database lock serializes startup, including stale socket removal.
	if fi, err := os.Lstat(socket); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return errors.New("control socket path is occupied")
		}
		if c, err := net.DialTimeout("unix", socket, time.Second); err == nil {
			c.Close()
			return errors.New("daemon already running")
		}
		if err = os.Remove(socket); err != nil {
			return err
		}
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer ln.Close()
	if err := os.Chmod(socket, 0600); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	var handlers sync.WaitGroup
	defer handlers.Wait()
	defer cancel()
	context.AfterFunc(ctx, func() { ln.Close() })
	handlers.Go(func() {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				m.tick()
			}
		}
	})
	slots := make(chan struct{}, 16)
	for {
		c, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if !sameUser(c) {
			c.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			c.Close()
			continue
		}
		handlers.Go(func() {
			defer func() { c.Close(); <-slots }()
			d, stop := context.WithTimeout(ctx, 40*time.Second)
			defer stop()
			context.AfterFunc(d, func() { c.Close() })
			c.SetReadDeadline(time.Now().Add(3 * time.Second))
			var q Request
			decoder := json.NewDecoder(io.LimitReader(c, 1<<20))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&q) != nil {
				return
			}
			res, err := m.handle(d, q)
			if err != nil {
				res = Result{Error: err.Error()}
			}
			json.NewEncoder(c).Encode(res)
		})
	}
}

var ErrOffline = errors.New("daemon unavailable — start it with tailshare service start or tailshare daemon")

func Call(paths Paths, q Request) (Result, error) {
	var res Result
	var base string
	if q.Action == "share" || q.Action == "links" {
		// Check before creating a share, so a bad setting can't leave an
		// active share behind when the client reports a configuration error.
		var err error
		base, err = paths.WebURL()
		if err != nil {
			return res, err
		}
	}
	c, err := net.DialTimeout("unix", paths.socket(), time.Second)
	if err != nil {
		return res, ErrOffline
	}
	defer c.Close()
	if !sameUser(c.(*net.UnixConn)) {
		return res, errors.New("daemon belongs to another user")
	}
	c.SetDeadline(time.Now().Add(45 * time.Second))
	if err := json.NewEncoder(c).Encode(q); err != nil {
		return res, err
	}
	if err := json.NewDecoder(io.LimitReader(c, 64<<20)).Decode(&res); err != nil {
		return res, err
	}
	if res.Error != "" {
		return Result{}, errors.New(res.Error)
	}
	if base != "" && res.Key != "" {
		// Construct from the key so older running daemons work as well.
		res.Link = base + "#" + res.Key
	}
	return res, nil
}
