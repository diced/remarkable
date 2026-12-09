package vault

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

const maxStateSize = 4 << 20

type validated interface{ Validate() error }

func Load(path string, value any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxStateSize {
		return errors.New("invalid state file")
	}
	switch value.(type) {
	case *Owner, *Reader, *Access:
		if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
			return errors.New("state file must be readable only by its owner")
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return errors.New("state file changed during open")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStateSize+1))
	if err != nil {
		return err
	}
	defer clear(raw)
	if len(raw) > maxStateSize {
		return errors.New("state exceeds size limit")
	}
	if err = json.Unmarshal(raw, value); err != nil {
		return errors.New("invalid state JSON")
	}
	if v, ok := value.(validated); ok {
		return v.Validate()
	}
	return nil
}

// Create publishes a new state file without replacing an existing identity.
// Save is an atomic update; callers lock the entire read/modify/write operation.
func Create(path string, value any) error { return write(path, value, true) }
func Save(path string, value any) error   { return write(path, value, false) }

func write(path string, value any, exclusive bool) error {
	if v, ok := value.(validated); ok {
		if err := v.Validate(); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	defer clear(raw)
	if len(raw) > maxStateSize {
		return errors.New("state exceeds size limit")
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".rmcsv-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(raw); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if exclusive {
		err = os.Link(tmp.Name(), path)
	} else {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
