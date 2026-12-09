package browser

import (
	"os"
	"path/filepath"
	"syscall"
)

// FILE_FLAG_DELETE_ON_CLOSE lets Windows reclaim the staged bytes after a crash.
// Keep the file handle private to this process (share mode zero).
func temporaryDownload(dir string) (*os.File, error) {
	const deleteOnClose = 0x04000000
	const temporary = 0x00000100
	name := filepath.Join(dir, "download-"+randomToken())
	path, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	handle, err := syscall.CreateFile(path, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.CREATE_NEW, deleteOnClose|temporary, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), name), nil
}
