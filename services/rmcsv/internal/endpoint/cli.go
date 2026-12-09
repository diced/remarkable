package endpoint

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
)

// Run gives network operations a cancellation signal and handles usage consistently.
func Run(name, usage string, command func(context.Context, string, []string) error) {
	if len(os.Args) == 1 || os.Args[1] == "help" || os.Args[1] == "-h" || os.Args[1] == "--help" {
		fmt.Fprintln(os.Stdout, usage)
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := command(ctx, os.Args[1], os.Args[2:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}

// StateFile locates endpoint state without creating any files or taking a lock.
func StateFile(dir, role string) (string, error) {
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(base, "rmcsv", role)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if err := ProtectActiveLibrary(dir); err != nil {
		return "", err
	}
	return filepath.Join(dir, "state.json"), nil
}

// StateLock serializes identity, rotation, pending publication and checkpoint updates.
// Lock the directory's stable lock file because state.json is replaced atomically.
func StateLock(dir, role string) (string, func(), error) {
	state, err := StateFile(dir, role)
	if err != nil {
		return "", nil, err
	}
	dir = filepath.Dir(state)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return "", nil, err
	}
	if !st.IsDir() || (runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0) {
		return "", nil, errors.New("state directory must be private (mode 0700) and may not be a symbolic link")
	}
	unlock, err := lockFile(filepath.Join(dir, ".lock"))
	if err != nil {
		return "", nil, err
	}
	return filepath.Join(dir, "state.json"), unlock, nil
}

func ReadFile(path string, limit int64, private bool) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || (private && runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0) {
		return nil, errors.New("input must be a regular file; private inputs require mode 0600 or 0400")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return nil, errors.New("input file changed while opening")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("input file is too large")
	}
	return b, nil
}

// CreateFile publishes through an exclusive hard link, so an interrupted write
// cannot leave half a recovery secret or silently overwrite an existing kit.
func CreateFile(path string, data []byte) error {
	if err := ProtectActiveLibrary(path); err != nil {
		return err
	}
	parent := filepath.Dir(path)
	f, err := os.CreateTemp(parent, ".rmcsv-output-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Link(f.Name(), path); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func Missing(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return fmt.Errorf("destination already exists: %s", path)
}

// ProtectActiveLibrary checks the nearest existing ancestor as outputs may be new.
// This keeps accidental output paths under the native document store read-only.
func ProtectActiveLibrary(path string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	native, err := filepath.EvalSymlinks("/home/root/.local/share/remarkable/xochitl")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	current, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			rel, err := filepath.Rel(native, resolved)
			if err != nil {
				return err
			}
			if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return errors.New("choose an output outside the active xochitl library")
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return err
		}
		current = parent
	}
}

// LockLibraryChanges serializes local approvals across independent writer profiles.
// Keep the lock outside the native directory so it never enters a signed backup.
func LockLibraryChanges(source string) (func(), error) {
	return lockFile(filepath.Join(filepath.Dir(source), ".rmcsv-"+filepath.Base(source)+"-changes.lock"))
}
