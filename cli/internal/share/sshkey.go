package share

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// SSH uses a separate persistent host identity inside the protected config
// directory. Never fall back to a temporary key or write one in the cwd.
func (p Paths) SSHHostKey() (ed25519.PrivateKey, error) {
	if err := privateDir(p.Config); err != nil {
		return nil, err
	}
	path := filepath.Join(p.Config, "ssh-host.key")
	f, err := openConfig(path)
	if os.IsNotExist(err) {
		seed := make([]byte, ed25519.SeedSize)
		rand.Read(seed)
		file, createErr := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if createErr != nil {
			return nil, createErr
		}
		_, err = file.Write(seed)
		closer := file.Close()
		if err != nil {
			return nil, err
		}
		if closer != nil {
			return nil, closer
		}
		f, err = openConfig(path)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readHostKey(f)
}

func readHostKey(f *os.File) (ed25519.PrivateKey, error) {
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !secureFile(f.Name(), fi, 0077) || fi.Size() != ed25519.SeedSize {
		return nil, errors.New("unsafe or invalid SSH host key")
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := io.ReadFull(f, seed); err != nil {
		return nil, err
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// The public allowlist is explicitly supplied by the operator at startup.
func ReadSSHKeys(path string) ([]byte, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f, err := openConfig(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !trustedList(path, fi) {
		return nil, errors.New("authorized keys must be a regular file controlled by this account")
	}
	const maxKeys = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxKeys+1))
	if err != nil || len(data) > maxKeys {
		return nil, errors.New("cannot read authorized keys (1 MiB maximum)")
	}
	return data, nil
}
