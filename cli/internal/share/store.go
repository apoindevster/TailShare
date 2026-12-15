//go:build linux

package share

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/tailscale/tailcat"
	bolt "go.etcd.io/bbolt"
)

type Paths struct{ Config, State, Runtime string }

func UserPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return Paths{}, err
	}
	dir := func(env, def string) string {
		base := os.Getenv(env)
		if !filepath.IsAbs(base) {
			base = def
		}
		return filepath.Join(base, "tailshare")
	}
	state := dir("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	runtime := state
	if base := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(base) {
		runtime = filepath.Join(base, "tailshare")
	}
	return Paths{filepath.Join(config, "tailshare"), state, runtime}, nil
}
func (p Paths) socket() string    { return filepath.Join(p.Runtime, "control.sock") }
func (p Paths) private() []string { return []string{p.Config, p.State, p.Runtime} }

func privateDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("private directory must be absolute")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0077 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("TailShare directories must be private and owned by this account (0700)")
	}
	return nil
}

type record struct {
	ID, Name         string
	Sources          []Source
	Created, Expires int64
	Limit, Uses      int
	Paused           bool
	Ended            string
	Identity         *tailcat.PrivateKey
	Token            string
	Visits           map[string]int // SHA-256 of reconnect ticket -> original ordinal
}

func (r record) expired() bool { return r.Expires > 0 && time.Now().UnixMilli() >= r.Expires }
func (r record) full() bool    { return r.Limit > 0 && r.Uses >= r.Limit }
func (r record) live() bool    { return !r.Paused && r.Ended == "" && !r.expired() }
func (r *record) end(reason string) {
	r.Ended = reason
	r.Identity = nil
	r.Token = ""
	r.Visits = nil
	r.Paused = false
}

type store struct {
	db   *bolt.DB
	seal cipher.AEAD
}

var shares = []byte("shares-v1")

func openStore(paths Paths) (*store, error) {
	for _, dir := range paths.private() {
		if err := privateDir(dir); err != nil {
			return nil, err
		}
	}
	dbPath := filepath.Join(paths.State, "state.db")
	keyPath := filepath.Join(paths.Config, "master.key")
	for _, p := range []string{keyPath, dbPath} {
		fi, err := os.Lstat(p)
		if err == nil && (!fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid())) {
			return nil, errors.New("insecure TailShare state or key permissions")
		}
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	key, err := os.ReadFile(keyPath)
	if os.IsNotExist(err) {
		if _, e := os.Stat(dbPath); !os.IsNotExist(e) {
			return nil, errors.New("existing state requires its original master.key")
		}
		key = make([]byte, 32)
		rand.Read(key)
		f, e := os.OpenFile(keyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return nil, e
		}
		_, e = f.Write(key)
		if e == nil {
			e = f.Sync()
		}
		if err = f.Close(); e != nil {
			return nil, e
		}
	}
	if err != nil || len(key) != 32 {
		return nil, errors.New("cannot load master.key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	seal, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	db, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, fmt.Errorf("cannot open local state (daemon already running?): %w", err)
	}
	return &store{db, seal}, nil
}
func (s *store) load() ([]record, error) {
	var out []record
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(shares)
		if b == nil {
			return nil
		}
		return b.ForEach(func(id, data []byte) error {
			plain, err := s.seal.Open(nil, nil, data, id)
			if err != nil {
				return errors.New("cannot decrypt local share state")
			}
			var r record
			if err = json.Unmarshal(plain, &r); err != nil || r.ID != string(id) || r.Ended == "" && (r.Identity == nil || r.Identity.Private.IsZero() || r.Identity.Public.PresharedKey.IsZero() || len(r.Token) != 64 || r.Visits == nil) {
				return errors.New("invalid share state")
			}
			out = append(out, r)
			return nil
		})
	})
	return out, err
}
func (s *store) save(r record) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	id := []byte(r.ID)
	value := s.seal.Seal(nil, nil, raw, id)
	return s.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(shares)
		if err != nil {
			return err
		}
		return b.Put(id, value)
	})
}

func (s *store) remove(id string) error {
	return s.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(shares).Delete([]byte(id)) })
}
