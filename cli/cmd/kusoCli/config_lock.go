package kusoCli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// configLockStale is how old a lock file is before it counts as left behind
// by a kuso that died. A save takes milliseconds.
const configLockStale = 10 * time.Second

// changeSavedConfig runs change with ~/.kuso locked and both files read
// again, so what another kuso process saved since this one started is kept:
// each save writes its whole file back.
func changeSavedConfig(change func() error) error {
	dir := filepath.Dir(defaultConfigPath())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	lock := filepath.Join(dir, ".lock")
	for {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("lock config: %w", err)
		}
		if st, serr := os.Stat(lock); serr == nil && time.Since(st.ModTime()) > configLockStale {
			_ = os.Remove(lock)
			continue
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer func() { _ = os.Remove(lock) }()
	loadInstances()
	loadCredentials()
	return change()
}
