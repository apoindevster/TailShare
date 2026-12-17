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
	"time"

	"github.com/tailscale/tailcat"
	bolt "go.etcd.io/bbolt"
)

type Paths struct{ Config, State, Runtime string }

func (p Paths) socket() string { return filepath.Join(p.Runtime, "control.sock") }
func (p Paths) private() []string {
	dirs := []string{p.Config}
	if p.State != p.Config {
		dirs = append(dirs, p.State)
	}
	if p.Runtime != p.State && p.Runtime != p.Config {
		dirs = append(dirs, p.Runtime)
	}
	return dirs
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
		if err == nil && (!fi.Mode().IsRegular() || !secureFile(p, fi, 0077)) {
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
		f, e := createPrivateFile(keyPath)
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
	db, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: time.Second, OpenFile: openDatabaseFile})
	if err != nil {
		return nil, fmt.Errorf("cannot open local state (daemon already running?): %w", err)
	}
	return &store{db, seal}, nil
}

// bbolt normally opens state with O_RDWR|O_CREATE. Create new files with
// the same protection as the master key, without changing existing ACLs.
func openDatabaseFile(path string, flags int, mode os.FileMode) (*os.File, error) {
	if flags == os.O_RDWR|os.O_CREATE {
		f, err := createPrivateFile(path)
		if !os.IsExist(err) {
			return f, err
		}
		flags &^= os.O_CREATE
	}
	return os.OpenFile(path, flags, mode)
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
