package share

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
)

var offline = network{testIdentity, func(context.Context, *tailcat.PrivateKey, func(net.Conn)) (io.Closer, error) {
	return io.NopCloser(strings.NewReader("")), nil
}}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func start(t *testing.T, paths Paths) *manager {
	t.Helper()
	m, err := newManager(paths, offline)
	check(t, err)
	return m
}
func ask(t *testing.T, m *manager, q Request) Result {
	t.Helper()
	r, err := m.handle(t.Context(), q)
	check(t, err)
	return r
}
func publish(t *testing.T, m *manager, limit int) (string, string) {
	t.Helper()
	name := filepath.Join(testDir(t), "live.bin")
	check(t, os.WriteFile(name, bytes.Repeat([]byte{3}, chunk*4), 0600))
	r := ask(t, m, Request{Action: "share", Paths: []string{name}, Duration: 3600000, Limit: limit})
	values, err := url.ParseQuery(r.Key)
	check(t, err)
	if r.Link != site+"#"+r.Key || len(values.Get("key")) != 64 || values.Get("share") == "" {
		t.Fatal("invalid invitation")
	}
	return r.Shares[0].ID, values.Get("key")
}

func TestDurablePolicy(t *testing.T) {
	paths := testPaths(t)
	m := start(t, paths)
	id, token := publish(t, m, 1)
	link := ask(t, m, Request{Action: "links", ID: id}).Link
	original := ask(t, m, Request{Action: "list"}).Shares[0]
	paused := ask(t, m, Request{Action: "pause", ID: id})
	if paused.Shares[0].State != "Paused" {
		t.Fatal("pause")
	}
	m.close()
	for _, path := range []string{filepath.Join(paths.Config, "master.key"), filepath.Join(paths.State, "state.db")} {
		fi, err := os.Stat(path)
		check(t, err)
		if !secureFile(path, fi, 0077) {
			t.Fatal("incorrect permissions")
		}
		b, err := os.ReadFile(path)
		check(t, err)
		if bytes.Contains(b, []byte(token)) || bytes.Contains(b, []byte("live.bin")) || bytes.Contains(b, []byte("privkey:")) {
			t.Fatal("plaintext state")
		}
	}
	m = start(t, paths)
	if ask(t, m, Request{Action: "list"}).Shares[0].State != "Paused" {
		t.Fatal("pause lost on restart")
	}
	for _, q := range []Request{{Action: "links", ID: id}, {Action: "remove", ID: id}, {Action: "extend", ID: id, Until: original.Expires - 100}} {
		if _, err := m.handle(t.Context(), q); err == nil {
			t.Fatal("unexpected operation allowed", q.Action)
		}
	}
	ask(t, m, Request{Action: "resume", ID: id})
	next := ask(t, m, Request{Action: "extend", ID: id, Duration: 60000})
	if next.Shares[0].Expires != original.Expires+60000 || ask(t, m, Request{Action: "links", ID: id}).Link != link {
		t.Fatal("extension changed link or wrong deadline")
	}
	ask(t, m, Request{Action: "revoke", ID: id})
	m.close()
	m = start(t, paths)
	defer m.close()
	if m.items[id].Identity != nil || m.items[id].Token != "" || m.items[id].run != nil {
		t.Fatal("revocation left credential or listener")
	}
	if _, err := m.handle(t.Context(), Request{Action: "resume", ID: id}); err == nil {
		t.Fatal("revoked share revived")
	}
	ask(t, m, Request{Action: "remove", ID: id})
	if len(ask(t, m, Request{Action: "list"}).Shares) != 0 {
		t.Fatal("history not cleared")
	}
	if _, err := os.Stat(original.Sources[0].Path); err != nil {
		t.Fatal("source was removed")
	}
}

func TestExpiryAcrossDowntimeAndKeyLoss(t *testing.T) {
	paths := testPaths(t)
	m := start(t, paths)
	id, _ := publish(t, m, 1)
	m.mu.Lock()
	r := m.items[id].record
	r.Expires = time.Now().Add(-time.Second).UnixMilli()
	err := m.store.save(r)
	m.mu.Unlock()
	check(t, err)
	m.close()
	m = start(t, paths)
	if m.items[id].Ended != "Expired" || m.items[id].run != nil {
		t.Fatal("expired share restored")
	}
	m.close()
	key := filepath.Join(paths.Config, "master.key")
	check(t, os.Remove(key))
	if db, err := openStore(paths); err == nil {
		db.db.Close()
		t.Fatal("regenerated key for existing database")
	}
	check(t, os.WriteFile(key, make([]byte, 32), 0600))
	if other, err := newManager(paths, offline); err == nil {
		other.close()
		t.Fatal("loaded with wrong key")
	}
	makePublic(t, key)
	if db, err := openStore(paths); err == nil {
		db.db.Close()
		t.Fatal("accepted insecure key")
	}
}

func connect(t *testing.T, m *manager, id, token string, resume any) net.Conn {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { b.Close() })
	check(t, b.SetDeadline(time.Now().Add(5*time.Second)))
	m.mu.Lock()
	s := m.items[id]
	run := s.run
	m.mu.Unlock()
	m.accept(s, run, a)
	send(t, b, message{Type: "hello", Version: 1, Token: token, Resume: resume, ExpiryUpdates: true})
	return b
}
func send(t *testing.T, c net.Conn, msg message) {
	t.Helper()
	b, err := json.Marshal(msg)
	check(t, err)
	header := []byte{1, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(header[1:], uint32(len(b)))
	_, err = c.Write(append(header, b...))
	check(t, err)
}
func frame(t *testing.T, c net.Conn) (byte, []byte) {
	t.Helper()
	var header [5]byte
	_, err := io.ReadFull(c, header[:])
	check(t, err)
	n := binary.BigEndian.Uint32(header[1:])
	if n > maxManifest {
		t.Fatal("oversized response")
	}
	b := make([]byte, n)
	_, err = io.ReadFull(c, b)
	check(t, err)
	return header[0], b
}

type response struct {
	Type, Code, ResumeToken, Message string
	Entries                          []entry
	ExpiresAt                        int64
}

func read(t *testing.T, c net.Conn, kind string) response {
	t.Helper()
	k, b := frame(t, c)
	var r response
	check(t, json.Unmarshal(b, &r))
	if k != 1 || r.Type != kind {
		t.Fatalf("expected %s, got %s (%s)", kind, r.Type, r.Code)
	}
	return r
}
func expectClosed(t *testing.T, c net.Conn) {
	t.Helper()
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestOneVisitWithReconnectAndGracefulExit(t *testing.T) {
	paths := testPaths(t)
	m := start(t, paths)
	id, token := publish(t, m, 1)
	expectClosed(t, connect(t, m, id, random(32), true))
	read(t, connect(t, m, id, token, random(32)), "error")
	if ask(t, m, Request{Action: "list"}).Shares[0].Uses != 0 {
		t.Fatal("failed auth spent a visit")
	}
	b := connect(t, m, id, token, true)
	manifest := read(t, b, "manifest")
	if len(manifest.ResumeToken) != 64 {
		t.Fatal("missing ticket")
	}
	read(t, connect(t, m, id, token, true), "error")
	b.Close()
	m.close()
	m = start(t, paths)
	defer m.close()
	b = connect(t, m, id, token, manifest.ResumeToken)
	if r := read(t, b, "manifest"); r.ResumeToken != manifest.ResumeToken {
		t.Fatal("ticket lost on restart")
	}
	ask(t, m, Request{Action: "extend", ID: id, Duration: 120000})
	if read(t, b, "expiry").ExpiresAt != manifest.ExpiresAt+120000 {
		t.Fatal("missing live update")
	}
	replacement := connect(t, m, id, token, manifest.ResumeToken)
	read(t, replacement, "manifest")
	expectClosed(t, b)
	send(t, replacement, message{Type: "bye"})
	read(t, replacement, "bye")
	expectClosed(t, replacement)
	summary := ask(t, m, Request{Action: "list"}).Shares[0]
	if summary.Uses != 1 || summary.State != "Exhausted" {
		t.Fatal("visit leaked or double-counted", summary.State, summary.Uses)
	}
}
func TestFileChangedMidstream(t *testing.T) {
	m := start(t, testPaths(t))
	defer m.close()
	id, token := publish(t, m, 1)
	b := connect(t, m, id, token, true)
	manifest := read(t, b, "manifest")
	get := message{Type: "get", ID: manifest.Entries[0].ID}
	send(t, b, get)
	read(t, b, "start")
	if k, data := frame(t, b); k != 2 || len(data) != chunk {
		t.Fatal("bad chunk")
	}
	r := ask(t, m, Request{Action: "list"})
	if len(r.Transfers) != 1 || r.Transfers[0].State != "Sending" {
		t.Fatal("missing progress")
	}
	path := r.Shares[0].Sources[0].Path
	// Overwrite in place. os.WriteFile truncates first and can cause a
	// legitimate early EOF, which is exercised separately.
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	check(t, err)
	_, err = f.WriteAt(bytes.Repeat([]byte{5}, 4*chunk), 0)
	check(t, f.Close())
	check(t, err)
	changed := time.UnixMilli(manifest.Entries[0].Modified).Add(-time.Minute)
	check(t, os.Chtimes(path, changed, changed))
	for i := 0; i < 3; i++ {
		if k, _ := frame(t, b); k != 2 {
			t.Fatal("expected file frame")
		}
	}
	if read(t, b, "error").Code != "changed" {
		t.Fatal("committed a mixed file")
	}
	if ask(t, m, Request{Action: "list"}).Transfers[0].State != "Interrupted" {
		t.Fatal("incorrect outcome")
	}
	for _, q := range []message{
		{Type: "get", ID: "../outside"}, {Type: "get", ID: get.ID, Offset: 1},
		{Type: "get", ID: get.ID, Offset: chunk, Prefix: random(32)},
	} {
		b = connect(t, m, id, token, manifest.ResumeToken)
		read(t, b, "manifest")
		send(t, b, q)
		if q.Prefix != "" {
			read(t, b, "checking")
		}
		read(t, b, "error")
	}
}
func TestExpiryInterruptsActiveTransfer(t *testing.T) {
	m := start(t, testPaths(t))
	defer m.close()
	id, token := publish(t, m, 1)
	b := connect(t, m, id, token, true)
	manifest := read(t, b, "manifest")
	send(t, b, message{Type: "get", ID: manifest.Entries[0].ID})
	read(t, b, "start")
	m.mu.Lock()
	m.items[id].Expires = time.Now().UnixMilli() - 1
	m.mu.Unlock()
	m.tick()
	// A write already in progress may reach the socket before cancellation.
	for {
		_, err := b.Read(make([]byte, chunk+5))
		if err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			break
		}
	}
	if _, err := m.handle(t.Context(), Request{Action: "extend", ID: id, Duration: 1000}); err == nil {
		t.Fatal("revived expired share")
	}
}
func TestLiveCatalogBoundaries(t *testing.T) {
	d := testDir(t)
	root := filepath.Join(d, "Album")
	check(t, os.Mkdir(root, 0700))
	file := filepath.Join(root, "hello")
	secret := filepath.Join(d, "secret")
	check(t, os.WriteFile(file, []byte("v1"), 0600))
	check(t, os.WriteFile(secret, []byte("secret"), 0600))
	check(t, os.Link(secret, filepath.Join(root, "alias")))

	check(t, os.WriteFile(filepath.Join(root, ".hidden"), nil, 0600))
	addSpecialFiles(t, root, secret)
	s, err := sources([]string{root})
	check(t, err)
	cat, err := scan(s, nil, true)
	check(t, err)
	if len(cat.Entries) != 2 || cat.Files != 1 || cat.Entries[1].Path != "Album/hello" {
		t.Fatal("exposed unexpected path")
	}
	if _, err := scan(s, []string{root}, true); err == nil {
		t.Fatal("exposed private path")
	}
	for _, unsafe := range []string{".env", "a:b", "CON", "bad.", "a\n", "a\u202e", "a\\b", "e\u0301"} {
		if safeName(unsafe) {
			t.Fatal("accepted unsafe filename")
		}
	}
	// Two separately selected names must collide even on case-insensitive hosts.
	upper := filepath.Join(d, "HELLO")
	check(t, os.WriteFile(upper, nil, 0600))
	separate, err := sources([]string{file, upper})
	check(t, err)
	if _, err := scan(separate, nil, true); err == nil {
		t.Fatal("case collision")
	}
	check(t, os.Remove(file))
	if _, err := scan(separate[:1], nil, true); err == nil {
		t.Fatal("missing file accepted at creation")
	}
	check(t, os.WriteFile(filepath.Join(root, "replacement"), nil, 0600))
	check(t, os.Rename(root, root+"-old"))
	linkDirectory(t, root)
	if _, err := openLocal(filepath.Join(root, "replacement")); err == nil {
		t.Fatal("followed substituted parent")
	}
	cat, err = scan(s, nil, false)
	check(t, err)
	if len(cat.Entries) != 0 {
		t.Fatal("symlinked root exposed")
	}
	check(t, os.Remove(root))
	check(t, os.Rename(root+"-old", root))
	check(t, os.WriteFile(filepath.Join(root, "new"), []byte("v2"), 0600))
	cat, err = scan(s, nil, false)
	check(t, err)
	if cat.Files != 2 || cat.Size != 2 {
		t.Fatal("live updates missing")
	}
	other := filepath.Join(d, "another")
	check(t, os.WriteFile(other, nil, 0600))
	cat, err = scan(append(separate[:1], Source{Path: other}), nil, false)
	check(t, err)
	if cat.Files != 1 || cat.Entries[0].Path != "another" {
		t.Fatal("deletion hid other sources")
	}
}
func TestRuntimeFallback(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("XDG_STATE_HOME", testDir(t))
	p, err := UserPaths()
	check(t, err)
	if p.Runtime != p.State {
		t.Fatal("missing runtime directory should fall back to state")
	}
}

func startTestDaemon(t *testing.T, paths Paths, n network) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, paths, n) }()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("daemon stopped: %v", err)
		}
	})
	t.Cleanup(stop)
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := Call(paths, Request{Action: "list"}); err == nil {
			return stop
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPrivateSocket(t *testing.T) {
	t.Setenv("TAILSHARE_WEB_URL", "")
	paths := testPaths(t)
	stop := startTestDaemon(t, paths, offline)
	verifyEndpoint(t, paths)
	dir := testDir(t)
	const saved = "https://files.example.org/receiver/"
	_, err := paths.SaveWebURL(saved)
	check(t, err)
	out, err := Call(paths, Request{Action: "share", Paths: []string{dir}})
	check(t, err)
	if out.Key == "" || len(out.Shares) != 1 || out.Link != saved+"#"+out.Key {
		t.Fatal("missing result")
	}
	links := Request{Action: "links", ID: out.Shares[0].ID}
	t.Setenv("TAILSHARE_WEB_URL", "https://other.example.org")
	override, err := Call(paths, links)
	check(t, err)
	if override.Key != out.Key || override.Link != "https://other.example.org/#"+out.Key {
		t.Fatal("override changed credentials or did not replace the base URL")
	}
	t.Setenv("TAILSHARE_WEB_URL", "https://example.org/#do-not-print-this")
	if _, err := Call(paths, Request{Action: "share", Paths: []string{dir}}); !errors.Is(err, errWebURL) {
		t.Fatal("invalid override did not prevent share creation")
	}
	list, err := Call(paths, Request{Action: "list"})
	check(t, err)
	if list.Key != "" || list.Link != "" || len(list.Shares) != 1 || list.Shares[0].Uses != 0 {
		t.Fatal("unsafe list")
	}
	t.Setenv("TAILSHARE_WEB_URL", "")
	restored, err := Call(paths, links)
	check(t, err)
	if restored.Link != out.Link {
		t.Fatal("lost saved setting")
	}
	check(t, paths.ResetWebURL())
	defaultLink, err := Call(paths, links)
	check(t, err)
	if defaultLink.Link != site+"#"+out.Key {
		t.Fatal("reset failed")
	}
	stop()
	if _, err := Call(paths, Request{Action: "list"}); !errors.Is(err, ErrOffline) {
		t.Fatal("socket still active")
	}
}

func TestUnicodeSource(t *testing.T) {
	root := filepath.Join(testDir(t), "Album")
	check(t, os.Mkdir(root, 0700))
	name := filepath.Join(root, "Cafe\u0301.jpg")
	check(t, os.WriteFile(name, []byte("example"), 0600))
	src, err := sources([]string{root})
	check(t, err)
	cat, err := scan(src, nil, true)
	check(t, err)
	if cat.Files != 1 || cat.Entries[1].Path != "Album/Café.jpg" {
		t.Fatal("incorrect browser path")
	}
	f, err := openLocal(cat.Entries[1].local)
	check(t, err)
	defer f.Close()
	if !cat.Entries[1].matches(f) {
		t.Fatal("cannot read the original spelling")
	}
}

func TestSSHKeyPermissions(t *testing.T) {
	p := testPaths(t)
	key, err := p.SSHHostKey()
	check(t, err)
	again, err := p.SSHHostKey()
	check(t, err)
	if !bytes.Equal(key, again) {
		t.Fatal("host key changed")
	}
	path := filepath.Join(p.Config, "admins.pub")
	list, err := createPrivateFile(path)
	check(t, err)
	_, err = list.WriteString("placeholder")
	check(t, list.Close())
	check(t, err)
	if b, err := ReadSSHKeys(path); err != nil || string(b) != "placeholder" {
		t.Fatal("cannot read key list", err)
	}
	makePublic(t, path)
	if _, err := ReadSSHKeys(path); err == nil {
		t.Fatal("insecure key list")
	}
	makePublic(t, filepath.Join(p.Config, "ssh-host.key"))
	if _, err := p.SSHHostKey(); err == nil {
		t.Fatal("insecure host key")
	}
}
