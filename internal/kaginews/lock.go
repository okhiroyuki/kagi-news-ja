package kaginews

import (
	"os"
	"syscall"
)

// refreshLock takes an exclusive non-blocking flock on the lock file next to
// the database. It prevents two refresh runs at once (launchd agent and the
// server's manual refresh). The returned release function must be called when
// the run finishes; an error result means another run holds the lock.
func refreshLock(cfg *Config) (func(), error) {
	path := ResolveDBPath(cfg) + ".lock"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	release := func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	return release, nil
}
