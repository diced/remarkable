//go:build linux || darwin

package endpoint

import (
	"errors"
	"os"
	"syscall"
)

func lockFile(path string) (func(), error) {
	fd, err := syscall.Open(path, syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_CREAT|syscall.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another rmcsv operation is using this state directory")
		}
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}
