package share

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// Use a real directory tree and the same three private roots as a Linux
// service. File creation, cleanup and the first cache warmup are untimed.
func BenchmarkCatalog(b *testing.B) {
	for _, count := range []int{1000, 9800} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			base, err := filepath.EvalSymlinks(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			var protected []string
			for _, name := range []string{"config", "state", "runtime"} {
				dir := filepath.Join(base, name)
				if err := os.Mkdir(dir, 0700); err != nil {
					b.Fatal(err)
				}
				protected = append(protected, dir)
			}
			root := filepath.Join(base, "Album")
			for i := 0; i < count; i++ {
				dir := filepath.Join(root, fmt.Sprintf("Set-%03d", i/100))
				if i%100 == 0 {
					if err := os.MkdirAll(dir, 0700); err != nil {
						b.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("Photo-%05d.jpg", i)), nil, 0600); err != nil {
					b.Fatal(err)
				}
			}
			src := []Source{{root, true}}
			run := func() {
				cat, err := scan(src, protected, false)
				if err != nil || cat.Files != count {
					b.Fatalf("bad catalog: %v", err)
				}
			}
			run()
			b.ReportAllocs()
			for b.Loop() {
				run()
			}
		})
	}
}

// This isolates the Go sender: file I/O, SHA-256, framing, progress and a
// synchronous in-memory receiver. No TLS, DERP, network or browser is timed.
func BenchmarkStream(b *testing.B) {
	for _, tc := range []struct {
		name         string
		size, offset int64
	}{
		{"16MiB", 16 << 20, 0}, {"16MiB-half-resume", 16 << 20, 8 << 20}, {"1GiB", 1 << 30, 0},
	} {
		b.Run(tc.name, func(b *testing.B) {
			base, err := filepath.EvalSymlinks(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			name := filepath.Join(base, "data.bin")
			f, err := os.Create(name)
			if err != nil {
				b.Fatal(err)
			}
			if err := f.Truncate(tc.size); err != nil {
				b.Fatal(err)
			}
			h := sha256.New()
			if _, err := io.CopyN(h, f, tc.offset); err != nil {
				b.Fatal(err)
			}
			if err := f.Close(); err != nil {
				b.Fatal(err)
			}
			cat, err := scan([]Source{{name, false}}, nil, true)
			if err != nil {
				b.Fatal(err)
			}
			e := cat.Entries[0]
			req := message{Type: "get", ID: e.ID, Offset: tc.offset, Prefix: hex.EncodeToString(h.Sum(nil))}
			writer, reader := net.Pipe()
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()
			p := &peer{mgr: &manager{}, share: &runtimeShare{}, conn: writer, ctx: ctx, cancel: cancel, recipient: 1}
			done := make(chan int64, 1)
			go func() {
				var bytes int64
				buf := make([]byte, chunk+5)
				for {
					n, err := reader.Read(buf)
					if err != nil {
						break
					}
					if n >= 5 && buf[0] == 2 {
						bytes += int64(n - 5)
					}
				}
				done <- bytes
			}()
			defer reader.Close()
			defer writer.Close()
			b.SetBytes(tc.size - tc.offset)
			b.ReportAllocs()
			for b.Loop() {
				if err := p.stream(e, req); err != nil {
					b.Fatal(err)
				}
			}
			writer.Close()
			if got := <-done; got != int64(b.N)*(tc.size-tc.offset) {
				b.Fatal("wrong byte count", got)
			}
		})
	}
}
