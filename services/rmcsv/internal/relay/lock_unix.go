//go:build linux || darwin

package relay

import (
	"errors"
	"os"
	"syscall"
)

func lockDirectory(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("cannot acquire exclusive data directory lock")
	}
	return nil
}
