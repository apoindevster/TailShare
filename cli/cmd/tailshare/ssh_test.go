package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/ssh"
	"github.com/apoindevster/TailShare/cli/internal/share"
	gossh "golang.org/x/crypto/ssh"
)

func testSigner(t *testing.T) gossh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}
func sshPaths(t *testing.T) share.Paths {
	// Windows runners can put an 8.3 alias in TEMP. Keep the production
	// rejection of short-name aliases and use the real test directory.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return share.Paths{Config: filepath.Join(root, "cfg"), State: filepath.Join(root, "state"), Runtime: filepath.Join(root, "run")}
}
func TestSSHConfig(t *testing.T) {
	paths := sshPaths(t)
	key := gossh.MarshalAuthorizedKey(testSigner(t).PublicKey())
	for _, data := range [][]byte{nil, []byte("# denied\n"), []byte("invalid"), append([]byte("restrict "), key...), append(key, []byte("invalid")...)} {
		if _, err := sshServer(paths, data); err == nil {
			t.Fatal("bad key list accepted")
		}
	}
	for _, args := range [][]string{nil, {"--listen", "0.0.0.0:22"}, {"--authorized-keys", "missing"}, {"--authorized-keys", "file", "--listen", ":22"}} {
		if err := runSSH(t.Context(), paths, args); err == nil {
			t.Fatal("started SSH with invalid arguments")
		}
	}
	first, err := sshServer(paths, key)
	if err != nil {
		t.Fatal(err)
	}
	second, err := sshServer(paths, key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.HostSigners[0].PublicKey().Marshal(), second.HostSigners[0].PublicKey().Marshal()) {
		t.Fatal("host identity changed")
	}
	if err := os.WriteFile(filepath.Join(paths.Config, "ssh-host.key"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := sshServer(paths, key); err == nil {
		t.Fatal("replaced damaged host identity")
	}
	if sshFilter(nil, tea.KeyPressMsg{Mod: tea.ModCtrl, Code: 'v'}) != nil || sshFilter(nil, tea.WindowSizeMsg{Width: 1 << 30, Height: 100}) != nil {
		t.Fatal("unsafe session input")
	}
}
func TestSSHManagement(t *testing.T) {
	signer := testSigner(t)
	paths := sshPaths(t)
	srv, err := sshServer(paths, gossh.MarshalAuthorizedKey(signer.PublicKey()))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Close()
	dial := func(name string, auth gossh.AuthMethod) (*gossh.Client, error) {
		return gossh.Dial("tcp", ln.Addr().String(), &gossh.ClientConfig{User: name, Auth: []gossh.AuthMethod{auth}, HostKeyCallback: gossh.FixedHostKey(srv.HostSigners[0].PublicKey()), Timeout: 5 * time.Second})
	}
	public := gossh.PublicKeys(signer)
	for _, auth := range []gossh.AuthMethod{gossh.PublicKeys(testSigner(t)), gossh.Password("invalid")} {
		if c, err := dial("tailshare", auth); err == nil {
			c.Close()
			t.Fatal("unauthorized connection")
		}
	}
	if c, err := dial("other", public); err == nil {
		c.Close()
		t.Fatal("accepted another account")
	}
	client, err := dial("tailshare", public)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if c, err := client.Dial("tcp", ln.Addr().String()); err == nil {
		c.Close()
		t.Fatal("port forwarding accepted")
	}
	session := func(pty bool) *gossh.Session {
		t.Helper()
		s, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		if pty {
			if err := s.RequestPty("xterm", 24, 80, nil); err != nil {
				t.Fatal(err)
			}
		}
		return s
	}
	if session(false).Shell() == nil || session(true).Start("echo test") == nil || session(true).RequestSubsystem("sftp") == nil {
		t.Fatal("non-TUI requests allowed")
	}
	s := session(true)
	out, err := s.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Shell(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		var buf [4096]byte
		var screen strings.Builder
		for {
			n, err := out.Read(buf[:])
			if err != nil {
				done <- err
				return
			}
			screen.Write(buf[:n])
			if strings.Contains(screen.String(), "Daemon") && strings.Contains(screen.String(), "SSH") {
				break
			}
		}
		if err := s.WindowChange(30, 100); err != nil {
			done <- err
			return
		}
		if _, err := io.WriteString(in, "q"); err != nil {
			done <- err
			return
		}
		io.Copy(io.Discard, out)
		done <- s.Wait()
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("TUI did not render and detach")
	}
}

// OpenSSH can keep the transport open when an individual session is closed.
func TestSSHChannelDisconnect(t *testing.T) {
	signer := testSigner(t)
	srv, err := sshServer(sshPaths(t), gossh.MarshalAuthorizedKey(signer.PublicKey()))
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{}, 2)
	original := srv.Handler
	srv.Handler = func(s ssh.Session) { defer func() { finished <- struct{}{} }(); original(s) }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Close()
	client, err := gossh.Dial("tcp", ln.Addr().String(), &gossh.ClientConfig{User: "tailshare", Auth: []gossh.AuthMethod{gossh.PublicKeys(signer)}, HostKeyCallback: gossh.FixedHostKey(srv.HostSigners[0].PublicKey()), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for i := 0; i < 2; i++ {
		s, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		if err = s.RequestPty("xterm", 24, 80, nil); err != nil {
			t.Fatal(err)
		}
		if err = s.Shell(); err != nil {
			t.Fatal(err)
		}
		s.Close()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Fatal("TUI survived closed channel on a shared SSH connection")
		}
	}
}

func TestSSHChannelLimits(t *testing.T) {
	signer := testSigner(t)
	srv, err := sshServer(sshPaths(t), gossh.MarshalAuthorizedKey(signer.PublicKey()))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Close()
	client, err := gossh.Dial("tcp", ln.Addr().String(), &gossh.ClientConfig{User: "tailshare", Auth: []gossh.AuthMethod{gossh.PublicKeys(signer)}, HostKeyCallback: gossh.FixedHostKey(srv.HostSigners[0].PublicKey()), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var sessions []*gossh.Session
	for i := 0; i < maxSSHChannels; i++ {
		s, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, s)
	}
	if extra, err := client.NewSession(); err == nil {
		extra.Close()
		t.Fatal("accepted too many sessions")
	}
	if err := sessions[0].RequestPty("xterm", 24, 10000, nil); err == nil {
		t.Fatal("oversized PTY accepted")
	}
	s := sessions[1]
	if err := s.RequestPty("xterm", 24, 80, nil); err != nil {
		t.Fatal(err)
	}
	// A client may resize immediately after allocating its terminal, before
	// requesting an interactive session. Neither request may block the other.
	if err := s.WindowChange(30, 100); err != nil {
		t.Fatal(err)
	}
	ready := make(chan error, 1)
	go func() { ready <- s.Shell() }()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("resize before shell blocked the session")
	}
}

func TestSSHResizeBurst(t *testing.T) {
	in, out := make(chan ssh.Window), make(chan ssh.Window)
	go relaySizes(in, out)
	defer close(in)
	deadline := time.After(2 * time.Second)
	for _, w := range []ssh.Window{{Width: 80, Height: 24}, {Width: 120, Height: 40}, {Width: 1 << 30, Height: 1}} {
		select {
		case in <- w:
		case <-deadline:
			t.Fatal("SSH request loop blocked before shell")
		}
	}
	select {
	case w := <-out:
		if w.Width != 120 || w.Height != 40 {
			t.Fatal("expected latest safe size", w)
		}
	case <-deadline:
		t.Fatal("missing size update")
	}
}
