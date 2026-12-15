// Test-only loopback relay for the large-file benchmark. Both browsers see
// the same DERP region via separate loopback ports, so one side can go offline.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"time"

	"tailscale.com/derp/derpserver"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

type connKey struct{}

type endpoint struct {
	mu     sync.Mutex
	active map[net.Conn]bool
	until  time.Time
}

func (e *endpoint) interrupt(duration time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.until = time.Now().Add(duration)
	fmt.Println("interrupted", len(e.active))
	for c := range e.active {
		c.Close()
	}
}

func (e *endpoint) start(relay http.Handler) *httptest.Server {
	e.active = make(map[net.Conn]bool)
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	server.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, connKey{}, c)
	}
	addr := server.Listener.Addr().(*net.TCPAddr)
	origin := "https://" + addr.String()
	mux.HandleFunc("/derp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != origin || r.Host != addr.String() {
			http.Error(w, "test origin only", http.StatusForbidden)
			return
		}
		c := r.Context().Value(connKey{}).(net.Conn)
		e.mu.Lock()
		if time.Now().Before(e.until) {
			e.mu.Unlock()
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		e.active[c] = true
		e.mu.Unlock()
		defer func() {
			e.mu.Lock()
			delete(e.active, c)
			e.mu.Unlock()
		}()
		relay.ServeHTTP(w, r)
	})
	mux.HandleFunc("/derpmap.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"Regions":{"909":{"RegionID":909,"RegionCode":"loop","RegionName":"Loopback","Nodes":[{"Name":"909a","RegionID":909,"HostName":"127.0.0.1","IPv4":"127.0.0.1","DERPPort":%d,"STUNPort":-1}]}}}`, addr.Port)
	})
	mux.Handle("/", http.FileServer(http.Dir("../dist")))
	server.StartTLS()
	return server
}

func main() {
	seconds, err := strconv.Atoi(os.Getenv("TAILSHARE_OUTAGE_SECONDS"))
	if err != nil || seconds < 1 || seconds > 120 {
		panic("expected outage duration of 1 to 120 seconds")
	}
	duration := time.Duration(seconds) * time.Second
	d := derpserver.New(key.NewNode(), logger.Discard)
	defer d.Close()
	relay := derpserver.AddWebSocketSupport(d, derpserver.Handler(d))
	var sender, receiver endpoint
	a, b := sender.start(relay), receiver.start(relay)
	defer a.Close()
	defer b.Close()
	spki := sha256.Sum256(a.Certificate().RawSubjectPublicKeyInfo)
	json.NewEncoder(os.Stdout).Encode([]string{a.URL, b.URL, base64.StdEncoding.EncodeToString(spki[:])})
	// No HTTP control surface. EOF from the Playwright test ends the fixture.
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		switch scanner.Text() {
		case "receiver":
			receiver.interrupt(duration)
		case "sender":
			sender.interrupt(duration)
		}
	}
}
