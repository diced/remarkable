//go:build windows

package endpoint

import (
	"errors"
	"syscall"
)

func lockFile(path string) (func(), error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// Denying sharing holds the lock for this process and releases it on exit.
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, syscall.Errno(32)) {
			return nil, errors.New("another rmcsv operation is using this state directory")
		}
		return nil, err
	}
	return func() { _ = syscall.CloseHandle(h) }, nil
}
