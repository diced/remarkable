//go:build !windows

package browser

import "os"

// Unlink the file while still empty. The OS reclaims it even on forced exit.
func temporaryDownload(dir string) (*os.File, error) {
	f, err := os.CreateTemp(dir, "download-")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
