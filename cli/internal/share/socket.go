package share

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"
)

func Run(ctx context.Context, paths Paths) error { return run(ctx, paths, native) }
func run(ctx context.Context, paths Paths, n network) error {
	m, err := newManager(paths, n)
	if err != nil {
		return err
	}
	defer m.close()
	ln, err := listenLocal(paths)
	if err != nil {
		return err
	}
	defer ln.Close()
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
		c, err := ln.Accept()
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
	// The original Linux daemon exposes transfers in its list snapshot.
	transfersOnly := q.Action == "transfers"
	if transfersOnly {
		q.Action = "list"
	}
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
	c, err := dialLocal(paths)
	if err != nil {
		return res, ErrOffline
	}
	defer c.Close()
	if !sameUser(c) {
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
	if transfersOnly {
		res.Shares = nil
	}
	if base != "" && res.Key != "" {
		// Construct from the key so older running daemons work as well.
		res.Link = base + "#" + res.Key
	}
	return res, nil
}
