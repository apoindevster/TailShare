package share

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/logger"
)

const maxShares = 32
const maxTime = int64(365 * 24 * time.Hour / time.Millisecond)

type Request struct {
	Action, ID, Name string
	Paths            []string
	Duration         int64 // milliseconds, zero means never
	Until            int64 // absolute Unix milliseconds
	Limit            int
}
type Summary struct {
	ID, Name, State        string
	Sources                []Source
	Created, Expires       int64
	Limit, Uses, Connected int
	Files                  int
	Size                   int64
}
type Transfer struct {
	ShareID, Path, State         string
	Recipient                    int
	Bytes, Size, Started, Offset int64
}
type Result struct {
	Error     string     `json:",omitempty"`
	Shares    []Summary  `json:",omitempty"`
	Transfers []Transfer `json:",omitempty"`
	Link, Key string     `json:",omitempty"`
}
type runtimeShare struct {
	record
	run   *listener
	peers map[*peer]bool
	size  int64
	files int
}
type listener struct {
	cancel context.CancelFunc
	status string
}
type network struct {
	identity func(context.Context) (*tailcat.PrivateKey, error)
	listen   func(context.Context, *tailcat.PrivateKey, func(net.Conn)) (io.Closer, error)
}

var native = network{
	identity: func(ctx context.Context) (*tailcat.PrivateKey, error) {
		k := tailcat.NewPrivateKey()
		ci := k.Public
		ci.RegionID = -1
		if err := ci.Expand(ctx, tailcat.ExpandForServer); err != nil {
			return nil, errors.New("cannot discover a Tailcat relay")
		}
		if len(ci.Region) == 0 {
			return nil, errors.New("no Tailcat relay available")
		}
		k.Public.RegionID = ci.Region[0].RegionID
		return k, nil
	},
	listen: func(ctx context.Context, k *tailcat.PrivateKey, accept func(net.Conn)) (io.Closer, error) {
		return startServer(ctx, k, accept, nil)
	},
}

func startServer(ctx context.Context, k *tailcat.PrivateKey, accept func(net.Conn), region *tailcfg.DERPRegion) (io.Closer, error) {
	srv := &tailcat.Server{Region: region, Key: k.Private, PresharedKey: k.Public.PresharedKey, RegionID: k.Public.RegionID, Logf: logger.Discard}
	srv.OnTCP = func(port uint16) func(net.Conn) {
		if port == 1443 {
			return accept
		}
		return nil
	}
	if err := srv.StartContext(ctx); err != nil {
		srv.Close()
		return nil, err
	}
	return srv, nil
}

type manager struct {
	mu      sync.Mutex // serializes policy changes and durable admission decisions
	wg      sync.WaitGroup
	closed  bool
	paths   Paths
	store   *store
	net     network
	items   map[string]*runtimeShare
	history []Transfer
}

func random(n int) string { b := make([]byte, n); rand.Read(b); return hex.EncodeToString(b) }
func newManager(paths Paths, n network) (*manager, error) {
	db, err := openStore(paths)
	if err != nil {
		return nil, err
	}
	data, err := db.load()
	if err != nil {
		db.db.Close()
		return nil, err
	}
	m := &manager{store: db, paths: paths, net: n, items: map[string]*runtimeShare{}}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range data {
		s := &runtimeShare{record: r, files: -1, peers: map[*peer]bool{}}
		m.items[r.ID] = s
		m.reconcile(s)
	}
	return m, nil
}
func (m *manager) close() {
	m.mu.Lock()
	m.closed = true
	for _, s := range m.items {
		m.stop(s)
	}
	m.mu.Unlock()
	m.wg.Wait()
	m.store.db.Close()
}
func (m *manager) stop(s *runtimeShare) {
	if s.run != nil {
		s.run.cancel()
		s.run = nil
	}
	for p := range s.peers {
		p.cancel()
	}
}
func (m *manager) tick() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.items {
		if s.Ended == "" && (s.expired() || s.exhausted()) {
			m.reconcile(s)
		}
	}
}

// A disconnected browser can still own a visit. Keep its listener until
// the last ticket is surrendered, even when the share is at its limit.
func (s *runtimeShare) exhausted() bool {
	if !s.full() || len(s.Visits) > 0 {
		return false
	}
	for p := range s.peers {
		if p.admitted() {
			return false
		}
	}
	return true
}

// Called with m.mu held. An old listener is never allowed to admit clients
// after pause, revocation or replacement, including during startup.
func (m *manager) reconcile(s *runtimeShare) {
	if s.Ended == "" && (s.expired() || s.exhausted()) {
		r := s.record
		if s.expired() {
			r.end("Expired")
		} else {
			r.end("Exhausted")
		}
		if m.store.save(r) != nil {
			m.stop(s)
			return
		}
		s.record = r
	}
	if !s.live() || m.closed {
		m.stop(s)
		return
	}
	if s.run != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &listener{cancel: cancel, status: "Starting"}
	s.run = run
	identity := s.Identity
	m.wg.Go(func() {
		for ctx.Err() == nil {
			deadline, stop := context.WithTimeout(ctx, 30*time.Second)
			server, err := m.net.listen(deadline, identity, func(conn net.Conn) { m.accept(s, run, conn) })
			stop()
			m.mu.Lock()
			if err == nil {
				run.status = "Ready"
			} else {
				run.status = "Retrying"
			}
			m.mu.Unlock()
			if err == nil {
				<-ctx.Done()
				server.Close()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Second):
			}
		}
	})
}
func (s *runtimeShare) summary() Summary {
	state := "Paused"
	if s.run != nil {
		state = s.run.status
	}
	connected := 0
	for p := range s.peers {
		if p.admitted() {
			connected++
			if p.transfer != nil {
				state = "Sending"
			}
		}
	}
	if s.full() && state == "Ready" {
		state = "At limit"
	}
	if s.expired() {
		state = "Expired"
	}
	if s.Ended != "" {
		state = s.Ended
	}
	return Summary{s.ID, s.Name, state, s.Sources, s.Created, s.Expires, s.Limit, s.Uses, connected, s.files, s.size}
}
func (s *runtimeShare) invite(r *Result) error {
	if !s.live() || s.full() {
		return errors.New("invitation unavailable")
	}
	r.Key = "share=" + url.QueryEscape(string(s.Identity.Public.Addr())) + "&key=" + s.Token
	r.Link = site + "#" + r.Key
	return nil
}
func expiry(req Request, previous int64) (int64, error) {
	now := time.Now().UnixMilli()
	if req.Duration < 0 || req.Duration > maxTime || req.Until < 0 || req.Until > 0 && req.Duration != 0 {
		return 0, errors.New("invalid expiry")
	}
	deadline := req.Until
	if req.Duration > 0 {
		deadline = max(previous, now) + req.Duration
	}
	if deadline != 0 && (deadline <= max(previous, now) || deadline > now+maxTime) {
		return 0, errors.New("expiry must move forward and be within 365 days")
	}
	return deadline, nil
}
func (m *manager) create(ctx context.Context, req Request) (Result, error) {
	var out Result
	src, err := sources(req.Paths)
	if err != nil {
		return out, err
	}
	if req.Name == "" {
		req.Name = filepath.Base(src[0].Path)
		if len(src) > 1 {
			req.Name += fmt.Sprintf(" + %d", len(src)-1)
		}
	}
	if len(req.Name) > 255 || !utf8.ValidString(req.Name) || strings.TrimSpace(req.Name) == "" || strings.IndexFunc(req.Name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return out, errors.New("invalid share name")
	}
	if req.Limit < 0 || req.Limit > 1000 {
		return out, errors.New("visit limit must be 0 to 1000")
	}
	cat, err := scan(src, m.paths.private(), true)
	if err != nil {
		return out, err
	}
	if _, err := expiry(req, 0); err != nil {
		return out, err
	}
	key, err := m.net.identity(ctx)
	if err != nil {
		return out, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || ctx.Err() != nil {
		return out, errors.New("daemon stopping")
	}
	count := 0
	for _, s := range m.items {
		if s.Ended == "" {
			count++
		}
	}
	if count >= maxShares {
		return out, errors.New("revoke an existing share first (32 share limit)")
	}
	deadline, err := expiry(req, 0)
	if err != nil {
		return out, err
	}
	r := record{ID: random(6), Name: req.Name, Created: time.Now().UnixMilli(), Expires: deadline, Limit: req.Limit, Sources: src, Token: random(32), Identity: key, Visits: map[string]int{}}
	if _, exists := m.items[r.ID]; exists {
		return out, errors.New("retry share creation")
	}
	if err = m.store.save(r); err != nil {
		return out, err
	}
	s := &runtimeShare{record: r, files: cat.Files, size: cat.Size, peers: map[*peer]bool{}}
	m.items[s.ID] = s
	m.reconcile(s)
	out.Shares = []Summary{s.summary()}
	err = s.invite(&out)
	return out, err
}
func (m *manager) handle(ctx context.Context, q Request) (Result, error) {
	if q.Action == "share" {
		return m.create(ctx, q)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out Result
	if m.closed {
		return out, errors.New("daemon stopping")
	}
	if q.Action == "list" {
		for _, s := range m.items {
			out.Shares = append(out.Shares, s.summary())
			for p := range s.peers {
				if p.transfer != nil {
					out.Transfers = append(out.Transfers, *p.transfer)
				}
			}
		}
		sort.Slice(out.Shares, func(i, j int) bool { return out.Shares[i].Created > out.Shares[j].Created })
		out.Transfers = append(out.Transfers, m.history...)
		return out, nil
	}
	s := m.items[q.ID]
	if s == nil {
		return out, errors.New("unknown share ID (see tailshare list)")
	}
	m.reconcile(s)
	if q.Action == "remove" {
		if s.Ended == "" {
			return out, errors.New("revoke the share first")
		}
		if err := m.store.remove(s.ID); err != nil {
			return out, err
		}
		delete(m.items, s.ID)
		return out, nil
	}
	if s.Ended != "" || s.expired() {
		return out, errors.New("share ended")
	}
	r := s.record
	switch q.Action {
	case "links":
		err := s.invite(&out)
		return out, err
	case "inspect":
		m.mu.Unlock()
		cat, err := scan(r.Sources, m.paths.private(), false)
		m.mu.Lock()
		if err != nil {
			return out, err
		}
		s.size = cat.Size
		s.files = cat.Files
		out.Shares = []Summary{s.summary()}
		return out, nil
	case "pause":
		r.Paused = true
	case "resume":
		r.Paused = false
	case "revoke":
		r.end("Revoked")
	case "extend":
		if r.Expires == 0 {
			return out, errors.New("share already has no expiry")
		}
		d, err := expiry(q, r.Expires)
		if err != nil {
			return out, err
		}
		r.Expires = d
	default:
		return out, errors.New("unknown action")
	}
	if err := m.store.save(r); err != nil {
		return out, err
	}
	s.record = r
	m.reconcile(s)
	if q.Action == "extend" {
		for p := range s.peers {
			if p.updates && p.admitted() {
				select {
				case p.renew <- struct{}{}:
				default:
				}
			}
		}
	}
	out.Shares = []Summary{s.summary()}
	return out, nil
}

// Check capacity and ticket ownership before expensive filesystem work. The
// check must be repeated under the manager lock when spending a visit.
func (s *runtimeShare) admission(resume any) (*peer, error) {
	var ticketID string
	switch v := resume.(type) {
	case string:
		ticketID = digest(v)
		if len(v) != 64 || s.Visits[ticketID] == 0 {
			return nil, errors.New("This recipient session has ended.")
		}
	case nil, bool:
		if s.full() {
			return nil, errors.New("All uses of this share have been consumed.")
		}
		if v == true && len(s.Visits) >= 64 {
			return nil, errors.New("Too many paused recipient sessions.")
		}
	default:
		return nil, errors.New("Invalid invitation.")
	}
	total := 0
	var old *peer
	for c := range s.peers {
		if !c.admitted() {
			continue
		}
		if ticketID != "" && c.ticket == ticketID {
			old = c
			continue
		}
		total++
	}
	if total >= 4 {
		return nil, errBusy
	}
	return old, nil
}

// Persist a hashed ticket before sending it. A reconnect can replace its
// own stream even if all new visits are taken.
func (m *manager) admit(s *runtimeShare, p *peer, resume any) (string, error) {
	old, err := s.admission(resume)
	if err != nil {
		return "", err
	}
	ticket, rejoin := resume.(string)
	if resume == true {
		ticket = random(32)
	}
	if !rejoin {
		r := s.record
		r.Uses++
		if ticket != "" {
			r.Visits = maps.Clone(r.Visits)
			r.Visits[digest(ticket)] = r.Uses
		}
		if err := m.store.save(r); err != nil {
			return "", errors.New("Unable to save recipient session.")
		}
		s.record = r
	}
	if old != nil {
		old.cancel()
	}
	p.recipient = s.Uses
	if ticket != "" {
		p.ticket = digest(ticket)
		p.recipient = s.Visits[p.ticket]
	}
	return ticket, nil
}
