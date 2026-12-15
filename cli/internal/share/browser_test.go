//go:build linux

package share

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/derp/derpserver"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

func testPaths(t *testing.T) Paths {
	d := t.TempDir()
	return Paths{filepath.Join(d, "config"), filepath.Join(d, "state"), filepath.Join(d, "run")}
}
func testIdentity(context.Context) (*tailcat.PrivateKey, error) {
	k := tailcat.NewPrivateKey()
	k.Public.RegionID = 909
	return k, nil
}

// This fixture and its TLS trust exception are compiled only into go test.
// The browser and native sender connect to the same private DERP relay.
func TestBrowser(t *testing.T) {
	if os.Getenv("TAILSHARE_BROWSER_TEST") != "1" {
		t.Skip("opt-in Playwright test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	d := derpserver.New(key.NewNode(), logger.Discard)
	defer d.Close()
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(mux)
	addr := srv.Listener.Addr().(*net.TCPAddr)
	region := &tailcfg.DERPRegion{RegionID: 909, RegionCode: "loop", RegionName: "Loopback", Nodes: []*tailcfg.DERPNode{{Name: "909a", RegionID: 909, HostName: "127.0.0.1", IPv4: "127.0.0.1", IPv6: "none", InsecureForTests: true, DERPPort: addr.Port, STUNPort: -1}}}
	mux.Handle("/derp", derpserver.AddWebSocketSupport(d, derpserver.Handler(d)))
	mux.HandleFunc("/derpmap.json", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Regions": map[string]any{"909": region}})
	})
	mux.Handle("/", http.FileServer(http.Dir("../../../dist")))
	srv.StartTLS()
	defer srv.Close()
	spki := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	n := network{testIdentity, func(ctx context.Context, k *tailcat.PrivateKey, accept func(net.Conn)) (io.Closer, error) {
		return startServer(ctx, k, accept, region)
	}}
	paths := testPaths(t)
	dir := filepath.Join(t.TempDir(), "Album")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "track.bin")
	if err := os.WriteFile(file, bytes.Repeat([]byte{31}, 2<<20), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAILSHARE_WEB_URL", "")
	_, err := paths.SaveWebURL(srv.URL)
	check(t, err)
	stop := startTestDaemon(t, paths, n)
	res, err := Call(paths, Request{Action: "share", Paths: []string{dir}, Limit: 1})
	check(t, err)
	linked, err := Call(paths, Request{Action: "share", Paths: []string{file}, Limit: 1})
	check(t, err)
	stop()
	// The original invitation must survive a completely new daemon.
	m, err := newManager(paths, n)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	payload, _ := json.Marshal([]string{srv.URL, base64.StdEncoding.EncodeToString(spki[:]), res.Key, dir, linked.Link})
	cmd := exec.CommandContext(ctx, "node", "browser.mjs")
	cmd.Stdin = bytes.NewReader(payload)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser check: %v: %.1200s", err, b)
	}
	list, err := m.handle(ctx, Request{Action: "list"})
	if err != nil || len(list.Shares) != 2 || list.Shares[0].Uses != 1 || list.Shares[1].Uses != 1 {
		t.Fatal("refresh or resume lost its one-use visit")
	}
	resumed := false
	for _, tr := range list.Transfers {
		if tr.State == "Sent" && tr.Offset > 0 {
			resumed = true
		}
	}
	if !resumed {
		t.Fatal("expected a verified nonzero resume")
	}
}
