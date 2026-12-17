package share

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"sync"
	"time"
)

const chunk = 64 << 10

var errBusy = errors.New("All four recipient slots are in use.")
var errChanged = errors.New("A shared file changed. Refresh the file list before downloading again.")

func digest(token string) string { d := sha256.Sum256([]byte(token)); return hex.EncodeToString(d[:]) }
func deadline(ms int64) any {
	if ms == 0 {
		return nil
	}
	return ms
}

type message struct {
	Type          string `json:"type"`
	ID            string `json:"id"`
	Version       int    `json:"version"`
	Token         string `json:"token"`
	Resume        any    `json:"resume"`
	ExpiryUpdates bool   `json:"expiryUpdates"`
	Offset        int64  `json:"offset"`
	Prefix        string `json:"prefixSha256"`
}
type peer struct {
	mgr    *manager
	share  *runtimeShare
	conn   net.Conn
	ctx    context.Context
	cancel context.CancelFunc
	write  sync.Mutex
	renew  chan struct{}
	// Protected by mgr.mu
	recipient int
	updates   bool
	ticket    string
	transfer  *Transfer
}

func (p *peer) admitted() bool { return p.recipient > 0 && p.ctx.Err() == nil }
func (m *manager) accept(s *runtimeShare, l *listener, conn net.Conn) {
	m.mu.Lock()
	if m.closed || s.run != l || !s.live() || len(s.peers) >= 8 {
		m.mu.Unlock()
		conn.Close()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &peer{mgr: m, share: s, conn: conn, ctx: ctx, cancel: cancel, renew: make(chan struct{}, 1)}
	s.peers[p] = true
	m.wg.Go(func() {
		defer conn.Close()
		context.AfterFunc(ctx, func() { conn.Close() })
		defer func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			cancel()
			delete(s.peers, p)
			if !m.closed && s.Ended == "" && s.exhausted() {
				m.reconcile(s)
			}
		}()
		p.serve()
	})
	m.mu.Unlock()
}
func (p *peer) read(wait time.Duration) (message, error) {
	var header [5]byte
	p.conn.SetReadDeadline(time.Now().Add(wait))
	var msg message
	if _, err := io.ReadFull(p.conn, header[:]); err != nil {
		return msg, err
	}
	n := binary.BigEndian.Uint32(header[1:])
	if header[0] != 1 || n == 0 || n > 4096 {
		return msg, errors.New("invalid control frame")
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(p.conn, body); err != nil {
		return msg, err
	}
	err := json.Unmarshal(body, &msg)
	return msg, err
}

// The first five bytes are reserved for type and payload length. Write the
// complete frame once. The caller owns its storage until Write returns.
func (p *peer) sendFrame(kind byte, frame []byte) error {
	p.write.Lock()
	defer p.write.Unlock()
	p.mgr.mu.Lock()
	valid := p.share.live() && p.ctx.Err() == nil
	p.mgr.mu.Unlock()
	if !valid {
		return net.ErrClosed
	}
	p.conn.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	frame[0] = kind
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(frame)-5))
	n, err := p.conn.Write(frame)
	if err == nil && n != len(frame) {
		err = io.ErrShortWrite
	}
	if err != nil {
		p.cancel()
	}
	return err
}
func (p *peer) json(v any) error {
	data, err := json.Marshal(v)
	if err != nil || len(data) > maxManifest {
		return errors.New("invalid response")
	}
	frame := make([]byte, 5+len(data))
	copy(frame[5:], data)
	return p.sendFrame(1, frame)
}
func (p *peer) reject(err error) {
	code := "rejected"
	if err == errBusy {
		code = "busy"
	} else if err == errChanged {
		code = "changed"
	}
	p.json(map[string]any{"type": "error", "code": code, "message": err.Error()})
}
func (p *peer) policies() {
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-p.renew:
			p.mgr.mu.Lock()
			expires := p.share.Expires
			p.mgr.mu.Unlock()
			if p.json(map[string]any{"type": "expiry", "expiresAt": deadline(expires)}) != nil {
				return
			}
		}
	}
}
func (p *peer) serve() {
	hello, err := p.read(10 * time.Second)
	if err != nil || hello.Type != "hello" || hello.Version != 1 {
		return
	}
	m, s := p.mgr, p.share
	m.mu.Lock()
	if !s.live() || p.ctx.Err() != nil || subtle.ConstantTimeCompare([]byte(hello.Token), []byte(s.Token)) != 1 {
		m.mu.Unlock()
		return
	}
	if _, err := s.admission(hello.Resume); err != nil {
		m.mu.Unlock()
		p.reject(err)
		return
	}
	roots := s.Sources
	m.mu.Unlock()
	cat, err := scan(roots, m.paths.private(), false)
	if err != nil {
		p.reject(errors.New("Shared source unavailable or exceeds browser limits."))
		return
	}
	m.mu.Lock()
	if !s.live() || p.ctx.Err() != nil {
		m.mu.Unlock()
		return
	}
	s.files = cat.Files
	s.size = cat.Size
	ticket, err := m.admit(s, p, hello.Resume)
	p.updates = hello.ExpiryUpdates
	expires := s.Expires
	m.mu.Unlock()
	if err != nil {
		p.reject(err)
		return
	}
	manifest := map[string]any{"type": "manifest", "version": 1, "entries": cat.Entries, "expiresAt": deadline(expires), "expiryUpdates": hello.ExpiryUpdates, "liveFiles": true}
	if ticket != "" {
		manifest["resumeToken"] = ticket
	}
	if p.json(manifest) != nil {
		return
	}
	if hello.ExpiryUpdates {
		m.wg.Go(p.policies)
	}
	for {
		req, err := p.read(30 * time.Minute)
		if err != nil || p.ctx.Err() != nil {
			return
		}
		if req.Type == "bye" {
			m.mu.Lock()
			if p.admitted() && s.Ended == "" && p.ticket != "" {
				r := s.record
				r.Visits = maps.Clone(r.Visits)
				delete(r.Visits, p.ticket)
				if m.store.save(r) == nil {
					s.record = r
				}
			}
			m.mu.Unlock()
			p.json(map[string]string{"type": "bye"})
			return
		}
		index, ok := cat.byID[req.ID]
		if req.Type != "get" || !ok {
			p.reject(errors.New("Invalid file request."))
			return
		}
		entry := cat.Entries[index]
		off := req.Offset
		if off < 0 || off > entry.Size || off != entry.Size && off%chunk != 0 || off > 0 && (ticket == "" || len(req.Prefix) != 64) {
			p.reject(errors.New("Invalid resume offset or verification digest."))
			return
		}
		if err := p.stream(entry, req); err != nil {
			if err == errChanged {
				p.reject(errChanged)
			}
			return
		}
	}
}
func (p *peer) finish(success bool) {
	m := p.mgr
	m.mu.Lock()
	defer m.mu.Unlock()
	t := p.transfer
	p.transfer = nil
	t.State = "Interrupted"
	if success {
		t.State = "Sent"
	}
	m.history = append([]Transfer{*t}, m.history...)
	if len(m.history) > 20 {
		m.history = m.history[:20]
	}
}
func (p *peer) stream(e entry, req message) error {
	f, err := openLocal(e.local)
	if err != nil {
		return errChanged
	}
	defer f.Close()
	if !e.matches(f) {
		return errChanged
	}
	h := sha256.New()
	// Reuse one frame for the file, including prefix verification and the
	// final short chunk. Concurrent expiry updates use their own control frame.
	// Keep full-size reads at a page-sized offset from the allocation.
	// Reading at byte 5 instead made large transfers slower in benchmarks.
	offset := 5
	if e.Size >= chunk {
		offset = 4096
	}
	frame := make([]byte, int64(offset)+min(int64(chunk), e.Size))[offset-5:]
	buf := frame[5:]
	var beat time.Time
	for n := int64(0); n < req.Offset; {
		if p.ctx.Err() != nil {
			return net.ErrClosed
		}
		if time.Since(beat) >= time.Second {
			if err := p.json(map[string]any{"type": "checking", "id": e.ID, "offset": req.Offset}); err != nil {
				return err
			}
			beat = time.Now()
		}
		b := buf[:min(int64(chunk), req.Offset-n)]
		if _, err := io.ReadFull(f, b); err != nil {
			return errChanged
		}
		h.Write(b)
		n += int64(len(b))
	}
	if req.Offset > 0 && hex.EncodeToString(h.Sum(nil)) != req.Prefix {
		return errChanged
	}
	m := p.mgr
	m.mu.Lock()
	p.transfer = &Transfer{ShareID: p.share.ID, Path: e.Path, Recipient: p.recipient, Started: time.Now().UnixMilli(), State: "Sending", Bytes: req.Offset, Offset: req.Offset, Size: e.Size}
	m.mu.Unlock()
	success := false
	defer func() { p.finish(success) }()
	if err := p.json(map[string]any{"type": "start", "id": e.ID, "size": e.Size, "offset": req.Offset}); err != nil {
		return err
	}
	for n := req.Offset; n < e.Size; {
		if p.ctx.Err() != nil {
			return net.ErrClosed
		}
		b := buf[:min(int64(chunk), e.Size-n)]
		if _, err := io.ReadFull(f, b); err != nil {
			return errChanged
		}
		h.Write(b)
		if err := p.sendFrame(2, frame[:5+len(b)]); err != nil {
			return err
		}
		n += int64(len(b))
		m.mu.Lock()
		p.transfer.Bytes = n
		m.mu.Unlock()
	}
	// Detect edits to the open inode and replacement/rename of the selected
	// path. Never commit a mixture of two versions, even at equal file sizes.
	current, err := openLocal(e.local)
	if err != nil {
		return errChanged
	}
	defer current.Close()
	if !e.matches(f) || !e.matches(current) {
		return errChanged
	}
	err = p.json(map[string]any{"type": "end", "id": e.ID, "sha256": hex.EncodeToString(h.Sum(nil))})
	success = err == nil
	return err
}
