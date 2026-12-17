package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/ssh"
	"charm.land/wish/v2"
	"github.com/apoindevster/TailShare/cli/internal/share"
	"github.com/charmbracelet/colorprofile"
	"github.com/spf13/pflag"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/net/netutil"
)

const sshUsage = `tailshare ssh --authorized-keys FILE [--listen 127.0.0.1:2222]

Run the management TUI in the foreground. Connect with ssh -t -p 2222 tailshare@127.0.0.1.
Use a dedicated file of trusted OpenSSH public keys, one per line without options.
Every listed key can manage all shares and publish files readable by this account.
Restart this command to reload keys. Ctrl+C stops SSH and leaves the daemon running.`

func runSSH(ctx context.Context, paths share.Paths, args []string) error {
	flags := pflag.NewFlagSet("ssh", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	addr := flags.String("listen", "127.0.0.1:2222", "SSH bind address")
	file := flags.String("authorized-keys", "", "OpenSSH public keys")
	err := flags.Parse(args)
	if errors.Is(err, pflag.ErrHelp) {
		fmt.Println(sshUsage)
		return nil
	}
	if err != nil || flags.NArg() != 0 || *file == "" {
		return errors.New("use tailshare ssh --authorized-keys FILE [--listen 127.0.0.1:2222]")
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil || host == "" {
		return errors.New("specify an explicit SSH listen host and port")
	}
	data, err := share.ReadSSHKeys(*file)
	if err != nil {
		return err
	}
	srv, err := sshServer(paths, data)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	fmt.Fprintf(os.Stderr, "TailShare management SSH listening on %s (user tailshare)\nHost key %s\n", ln.Addr(), gossh.FingerprintSHA256(srv.HostSigners[0].PublicKey()))
	stop := context.AfterFunc(ctx, func() { srv.Close(); ln.Close() })
	defer stop()
	err = srv.Serve(netutil.LimitListener(ln, 16))
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func sshServer(paths share.Paths, data []byte) (*ssh.Server, error) {
	allowed := map[string]bool{}
	for line := range bytes.Lines(data) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		key, _, opts, _, err := gossh.ParseAuthorizedKey(line)
		if err != nil || len(opts) > 0 || strings.HasSuffix(key.Type(), "-cert-v01@openssh.com") {
			return nil, errors.New("use plain OpenSSH public keys without options or certificates")
		}
		allowed[string(key.Marshal())] = true
	}
	if len(allowed) == 0 {
		return nil, errors.New("authorized keys file contains no public keys")
	}
	key, err := paths.SSHHostKey()
	if err != nil {
		return nil, err
	}
	signer, err := gossh.NewSignerFromKey(key)
	if err != nil {
		return nil, err
	}
	srv, err := wish.NewServer(
		func(s *ssh.Server) error { s.AddHostKey(signer); return nil },
		ssh.EmulatePty(),
		wish.WithPublicKeyAuth(func(ctx ssh.Context, key ssh.PublicKey) bool {
			return ctx.User() == "tailshare" && allowed[string(key.Marshal())]
		}),
		wish.WithIdleTimeout(30*time.Minute),
		wish.WithMaxTimeout(8*time.Hour),
	)
	if err != nil {
		return nil, err
	}
	srv.HandshakeTimeout = 10 * time.Second
	srv.PtyCallback = func(_ ssh.Context, p ssh.Pty) bool {
		return validSize(p.Window.Width, p.Window.Height) && len(p.Term) <= 128 && clean(p.Term) == p.Term
	}
	// A single OpenSSH transport may carry several independent channels.
	// Bound those too, and keep each terminal's lifecycle separate.
	slots := make(chan struct{}, maxSSHChannels)
	srv.ChannelHandlers = map[string]ssh.ChannelHandler{
		"session": func(server *ssh.Server, conn *gossh.ServerConn, ch gossh.NewChannel, ctx ssh.Context) {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				ch.Reject(gossh.ResourceShortage, "Too many management sessions")
				return
			}
			ssh.DefaultSessionHandler(server, conn, ch, &sshTerminal{Context: ctx})
		},
	}
	// Charm delivers the initial size and subsequent resizes on the same
	// request loop as "shell". Drain from PTY allocation onward, even if the
	// client resizes before requesting the TUI.
	emulate := srv.PtyHandler
	srv.PtyHandler = func(ctx ssh.Context, s ssh.Session, p ssh.Pty) (func() error, error) {
		closePty, err := emulate(ctx, s, p)
		if err != nil {
			return nil, err
		}
		term := ctx.(*sshTerminal)
		term.pty = p
		_, sizes, _ := s.Pty()
		term.changes = make(chan ssh.Window)
		go relaySizes(sizes, term.changes)
		return closePty, nil
	}
	srv.SessionRequestCallback = func(s ssh.Session, request string) bool {
		return request == "shell" && s.RawCommand() == "" && s.Context().(*sshTerminal).changes != nil
	}
	srv.Handler = func(s ssh.Session) { runTerminal(paths, s) }
	return srv, nil
}

const maxSSHChannels = 16

type sshTerminal struct {
	ssh.Context
	pty     ssh.Pty
	changes chan ssh.Window
}

// Keep only the newest valid size while the terminal is starting or busy.
// Closing the SSH channel must also close out if no shell was ever started.
func relaySizes(in <-chan ssh.Window, out chan<- ssh.Window) {
	defer close(out)
	var send chan<- ssh.Window
	var latest ssh.Window
	for {
		select {
		case w, ok := <-in:
			if !ok {
				return
			}
			if validSize(w.Width, w.Height) {
				latest, send = w, out
			}
		case send <- latest:
			send = nil
		}
	}
}

// The SSH context lasts for the whole connection. Closing just this window
// must stop its program and polling, even if a multiplexed client stays online.
func runTerminal(paths share.Paths, s ssh.Session) {
	term := s.Context().(*sshTerminal)
	ctx, cancel := context.WithCancel(term)
	defer cancel()
	env := []string{"TERM=" + term.pty.Term}
	ui := newUI(paths)
	ui.remote = true
	program := tea.NewProgram(ui, tea.WithInput(s), tea.WithOutput(s), tea.WithContext(ctx),
		tea.WithEnvironment(env), tea.WithColorProfile(colorprofile.Env(env)),
		tea.WithWindowSize(term.pty.Window.Width, term.pty.Window.Height), tea.WithoutSignalHandler(), tea.WithFilter(sshFilter))
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case w, ok := <-term.changes:
				if !ok {
					cancel()
					return
				}
				program.Send(tea.WindowSizeMsg{Width: w.Width, Height: w.Height})
			}
		}
	}()
	if _, err := program.Run(); err != nil && ctx.Err() == nil {
		s.Exit(1)
	}
}

func validSize(w, h int) bool { return w > 0 && h > 0 && w <= 512 && h <= 256 }

func sshFilter(_ tea.Model, msg tea.Msg) tea.Msg {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		if !validSize(v.Width, v.Height) {
			return nil
		}
	case tea.SuspendMsg:
		return nil
	case tea.KeyPressMsg:
		// Bubbles' default Ctrl+V reads the server clipboard. Only accept
		// terminal-supplied paste events over SSH.
		if v.String() == "ctrl+v" {
			return nil
		}
	}
	return msg
}
