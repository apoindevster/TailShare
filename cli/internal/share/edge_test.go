package share

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTransfersCommand(t *testing.T) {
	t.Setenv("TAILSHARE_WEB_URL", "")
	paths := testPaths(t)
	startTestDaemon(t, paths, offline)
	if _, err := Call(paths, Request{Action: "share", Paths: []string{testDir(t)}}); err != nil {
		t.Fatal(err)
	}
	result, err := Call(paths, Request{Action: "transfers"})
	check(t, err)
	if len(result.Shares) != 0 || result.Key != "" || result.Link != "" || len(result.Transfers) != 0 {
		t.Fatal("unexpected transfer response")
	}
}

func TestRecipientCapacityAndTicketReplacement(t *testing.T) {
	m := start(t, testPaths(t))
	defer m.close()
	id, token := publish(t, m, 0)
	var first net.Conn
	var ticket string
	for i := 0; i < 4; i++ {
		c := connect(t, m, id, token, true)
		r := read(t, c, "manifest")
		if i == 0 {
			first = c
			ticket = r.ResumeToken
		}
	}
	if r := read(t, connect(t, m, id, token, true), "error"); r.Code != "busy" {
		t.Fatal("fifth visit was not refused")
	}
	resumed := connect(t, m, id, token, ticket)
	if got := read(t, resumed, "manifest"); got.ResumeToken != ticket {
		t.Fatal("replacement consumed a new ticket")
	}
	expectClosed(t, first)
	if s := ask(t, m, Request{Action: "list"}).Shares[0]; s.Uses != 4 || s.Connected != 4 {
		t.Fatal("wrong connection accounting", s.Uses, s.Connected)
	}
	send(t, resumed, message{Type: "bye"})
	read(t, resumed, "bye")
	expectClosed(t, resumed)
	read(t, connect(t, m, id, token, ticket), "error")
	read(t, connect(t, m, id, token, true), "manifest")
	if s := ask(t, m, Request{Action: "list"}).Shares[0]; s.Uses != 5 || s.Connected != 4 {
		t.Fatal("did not free exactly one visit")
	}
}

func TestTransferBoundariesAndHistory(t *testing.T) {
	m := start(t, testPaths(t))
	defer m.close()
	id, token := publish(t, m, 0)
	path := ask(t, m, Request{Action: "list"}).Shares[0].Sources[0].Path
	sent, latest := 0, 0
	for _, size := range []int{0, 1, chunk - 1, chunk, chunk + 1, 2*chunk + 19} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			data := make([]byte, size)
			for i := range data {
				data[i] = byte(i*19 + i/chunk)
			}
			check(t, os.WriteFile(path, data, 0600))
			c := connect(t, m, id, token, true)
			r := read(t, c, "manifest")
			if len(r.Entries) != 1 || r.Entries[0].Size != int64(size) {
				t.Fatal("incorrect metadata")
			}
			for _, offset := range []int{0, min(size, chunk), size, 0} {
				req := message{Type: "get", ID: r.Entries[0].ID, Offset: int64(offset)}
				if offset > 0 {
					req.Prefix = checksum(data[:offset])
				}
				send(t, c, req)
				if offset > 0 {
					read(t, c, "checking")
				}
				read(t, c, "start")
				for pos := offset; pos < size; {
					k, part := frame(t, c)
					end := min(size, pos+chunk)
					if k != 2 || !bytes.Equal(part, data[pos:end]) {
						t.Fatal("bad chunk at", pos)
					}
					pos = end
				}
				k, body := frame(t, c)
				var end struct{ Type, SHA256 string }
				if k != 1 || json.Unmarshal(body, &end) != nil || end.Type != "end" || end.SHA256 != checksum(data) {
					t.Fatal("bad terminal digest")
				}
				sent++
				latest = size
			}
			send(t, c, message{Type: "bye"})
			read(t, c, "bye")
			expectClosed(t, c)
		})
	}
	result := ask(t, m, Request{Action: "list"})
	if sent > 0 && (len(result.Transfers) != min(sent, 20) || result.Transfers[0].Bytes != int64(latest) || result.Transfers[0].State != "Sent") {
		t.Fatal("recent history did not retain the newest 20 transfers")
	}
}

func checksum(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func TestMalformedFrames(t *testing.T) {
	for _, tc := range []struct {
		kind   byte
		length uint32
		data   string
	}{{0, 2, ""}, {1, 0, ""}, {1, 4097, ""}, {1, 1, "{"}, {1, 4, "{}"}} {
		a, b := net.Pipe()
		p := peer{conn: a}
		var header [5]byte
		header[0] = tc.kind
		binary.BigEndian.PutUint32(header[1:], tc.length)
		go func() { defer b.Close(); b.Write(append(header[:], tc.data...)) }()
		_, err := p.read(time.Second)
		a.Close()
		if err == nil {
			t.Fatal("accepted malformed control frame")
		}
	}
}

type shortWriter struct{ net.Conn }

func (s shortWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }
func TestShortFrameCancelsSession(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := peer{mgr: &manager{}, share: &runtimeShare{}, conn: shortWriter{a}, ctx: ctx, cancel: cancel}
	if err := p.json(message{Type: "bye"}); !errors.Is(err, io.ErrShortWrite) || ctx.Err() == nil {
		t.Fatal("failed frame did not cancel session", err)
	}
}

func TestPortableNameBoundaries(t *testing.T) {
	if !safeName(strings.Repeat("😀", 127)+"a") || safeName(strings.Repeat("😀", 128)) {
		t.Fatal("component length must use UTF-16 units")
	}
	d := testDir(t)
	var src []Source
	for i, name := range []string{"Café.txt", "Cafe\u0301.txt"} {
		dir := filepath.Join(d, fmt.Sprint(i))
		check(t, os.Mkdir(dir, 0700))
		path := filepath.Join(dir, name)
		check(t, os.WriteFile(path, nil, 0600))
		src = append(src, Source{Path: path})
	}
	if _, err := scan(src, nil, true); err == nil {
		t.Fatal("NFC collision accepted")
	}
	for _, p := range []string{filepath.Join(d, "private"), filepath.Join(d, "PRIVATE", "key")} {
		if !privatePath(p, filepath.Join(d, "private")) {
			t.Fatal("missed protected path")
		}
	}
	if privatePath(filepath.Join(d, "private-copy", "photo"), filepath.Join(d, "private")) {
		t.Fatal("blocked an unrelated sibling")
	}
}

func TestCatalogDepth(t *testing.T) {
	root := filepath.Join(testDir(t), "d")
	deep := root + strings.Repeat(string(filepath.Separator)+"d", 31)
	check(t, os.MkdirAll(deep, 0700))
	src := []Source{{root, true}}
	cat, err := scan(src, nil, true)
	check(t, err)
	if len(cat.Entries) != 32 {
		t.Fatal("32 levels must fit")
	}
	check(t, os.Mkdir(filepath.Join(deep, "d"), 0700))
	if _, err := scan(src, nil, true); err == nil {
		t.Fatal("accepted 33 levels")
	}
}

func TestAdmissionBeforeScan(t *testing.T) {
	m := start(t, testPaths(t))
	defer m.close()
	root := filepath.Join(testDir(t), "Album")
	check(t, os.Mkdir(root, 0700))
	share := ask(t, m, Request{Action: "share", Paths: []string{root}, Limit: 1})
	values, err := url.ParseQuery(share.Key)
	check(t, err)
	id, token := share.Shares[0].ID, values.Get("key")
	original := connect(t, m, id, token, true)
	ticket := read(t, original, "manifest").ResumeToken

	// Force any attempted catalog scan to fail. Invalid visits must be
	// refused before scanning, and a failed refresh must preserve the ticket.
	deep := root + strings.Repeat(string(filepath.Separator)+"d", 32)
	check(t, os.MkdirAll(deep, 0700))
	for _, tc := range []struct {
		resume any
		want   string
	}{
		{true, "All uses of this share have been consumed."},
		{strings.Repeat("x", 64), "This recipient session has ended."},
		{ticket, "Shared source unavailable or exceeds browser limits."},
	} {
		c := connect(t, m, id, token, tc.resume)
		if r := read(t, c, "error"); r.Message != tc.want {
			t.Fatalf("expected %q, got %q", tc.want, r.Message)
		}
		expectClosed(t, c)
	}
	if s := ask(t, m, Request{Action: "list"}).Shares[0]; s.Uses != 1 || s.Connected != 1 {
		t.Fatal("failed refresh displaced the active visit")
	}
	check(t, os.Remove(deep))
	if r := read(t, connect(t, m, id, token, ticket), "manifest"); r.ResumeToken != ticket || len(r.Entries) != 32 {
		t.Fatal("valid ticket did not recover")
	}
	expectClosed(t, original)
}

func TestCatalogIndexAndPrivateDirectory(t *testing.T) {
	root := filepath.Join(testDir(t), "Album")
	check(t, os.Mkdir(root, 0700))
	var src []Source
	for _, name := range []string{"z.txt", "a.txt", "m.txt"} {
		path := filepath.Join(root, name)
		check(t, os.WriteFile(path, []byte(name), 0600))
		src = append(src, Source{Path: path})
	}
	cat, err := scan(src, nil, true)
	check(t, err)
	if len(cat.byID) != len(src) || cat.Entries[0].Path != "a.txt" {
		t.Fatal("incorrect index")
	}
	for i, e := range cat.Entries {
		j, ok := cat.byID[e.ID]
		if !ok || i != j || e.local != filepath.Join(root, e.Path) {
			t.Fatal("wrong file after sorting")
		}
	}
	protected := filepath.Join(root, "nested", "TailShare")
	check(t, os.MkdirAll(protected, 0700))
	secret := filepath.Join(protected, "master.key")
	check(t, os.WriteFile(secret, nil, 0600))
	for _, s := range []Source{{root, true}, {protected, true}, {secret, false}} {
		if _, err := scan([]Source{s}, []string{protected}, false); !errors.Is(err, errPrivatePath) {
			t.Fatal("missed private directory", err)
		}
	}
	check(t, os.Rename(protected, protected+"-moved"))
	if _, err := scan([]Source{{root, true}}, []string{protected}, false); err == nil {
		t.Fatal("verified a share after losing the private directory")
	}
}

// net.Pipe has no buffered writes. Leaving a peer unread after "start"
// reliably stalls it while the other three readers continue independently.
func TestStalledRecipientIsolation(t *testing.T) {
	m := start(t, testPaths(t))
	defer m.close()
	id, token := publish(t, m, 0)
	var peers [4]net.Conn
	for i := range peers {
		c := connect(t, m, id, token, true)
		peers[i] = c
		manifest := read(t, c, "manifest")
		send(t, c, message{Type: "get", ID: manifest.Entries[0].ID})
		read(t, c, "start")
	}
	if got := ask(t, m, Request{Action: "list"}); len(got.Transfers) != 4 || got.Shares[0].Connected != 4 {
		t.Fatal("missing concurrent transfers")
	}
	want := bytes.Repeat([]byte{3}, chunk)
	for _, c := range peers[1:] {
		for range 4 {
			if k, b := frame(t, c); k != 2 || !bytes.Equal(b, want) {
				t.Fatal("bad concurrent payload")
			}
		}
		read(t, c, "end")
		send(t, c, message{Type: "bye"})
		read(t, c, "bye")
		expectClosed(t, c)
	}
	ask(t, m, Request{Action: "pause", ID: id})
	// Wait for the blocked write and the paused share's listener to stop.
	m.wg.Wait()
	expectClosed(t, peers[0])
	got := ask(t, m, Request{Action: "list"})
	if len(got.Transfers) != 4 || got.Shares[0].Connected != 0 || got.Shares[0].State != "Paused" {
		t.Fatal("pause did not finish pending transfers")
	}
	for _, tr := range got.Transfers {
		if tr.Recipient == 1 {
			if tr.State != "Interrupted" || tr.Bytes != 0 {
				t.Fatal("stalled transfer reported as sent")
			}
		} else if tr.State != "Sent" || tr.Bytes != 4*chunk {
			t.Fatal("completed transfer lost")
		}
	}
}

func TestTruncateDuringTransfer(t *testing.T) {
	m := start(t, testPaths(t))
	defer m.close()
	id, token := publish(t, m, 1)
	c := connect(t, m, id, token, true)
	manifest := read(t, c, "manifest")
	send(t, c, message{Type: "get", ID: manifest.Entries[0].ID})
	read(t, c, "start")
	if k, data := frame(t, c); k != 2 || len(data) != chunk {
		t.Fatal("missing initial data")
	}
	path := ask(t, m, Request{Action: "list"}).Shares[0].Sources[0].Path
	check(t, os.Truncate(path, 0))
	// The next chunk may already be waiting in the writer. No further
	// reads can succeed, and the file must never get an "end" frame.
	k, body := frame(t, c)
	if k == 2 && len(body) == chunk {
		k, body = frame(t, c)
	}
	var r response
	if k != 1 || json.Unmarshal(body, &r) != nil || r.Type != "error" || r.Code != "changed" {
		t.Fatal("missing early EOF notification")
	}
	expectClosed(t, c)
	got := ask(t, m, Request{Action: "list"}).Transfers
	if len(got) != 1 || got[0].State != "Interrupted" || got[0].Bytes > 2*chunk {
		t.Fatal("truncated file incorrectly recorded")
	}
}

func TestPrivateFileCreation(t *testing.T) {
	dir := filepath.Join(testDir(t), "config")
	check(t, privateDir(dir))
	path := filepath.Join(dir, "test.key")
	f, err := createPrivateFile(path)
	check(t, err)
	_, err = f.WriteString("original")
	check(t, f.Close())
	check(t, err)
	fi, err := os.Lstat(path)
	check(t, err)
	if !secureFile(path, fi, 0077) {
		t.Fatal("new file has unsafe permissions")
	}
	if other, err := createPrivateFile(path); !os.IsExist(err) {
		if other != nil {
			other.Close()
		}
		t.Fatal("expected exclusive creation", err)
	}
	data, err := os.ReadFile(path)
	check(t, err)
	if string(data) != "original" {
		t.Fatal("second creation modified existing data")
	}
	makePublic(t, path)
	if other, err := createPrivateFile(path); !os.IsExist(err) {
		if other != nil {
			other.Close()
		}
		t.Fatal("unexpected result for existing insecure file", err)
	}
	fi, err = os.Lstat(path)
	check(t, err)
	if secureFile(path, fi, 0077) {
		t.Fatal("existing insecure file was silently repaired")
	}
}
