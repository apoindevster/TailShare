package share

import (
	"os"
	"path/filepath"
)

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
