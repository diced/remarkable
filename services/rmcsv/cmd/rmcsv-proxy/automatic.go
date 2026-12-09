package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/vault"
)

const refreshPeriod = 24 * time.Hour

var errBaseline = errors.New("publish a reviewed baseline before using automatic sync")

type watchState struct {
	source   *library.SourceStamp
	head     string
	epoch    uint64
	verified time.Time
}

func automatic(ctx context.Context, o options, watch bool) error {
	if watch && (o.interval < time.Second || o.interval > refreshPeriod) {
		return errors.New("watch interval must be between one second and one day")
	}
	state, err := endpoint.StateFile(o.stateDir, "proxy")
	if err != nil {
		return err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(state))
	if errors.Is(err, os.ErrNotExist) {
		return errBaseline
	}
	if err != nil {
		return err
	}
	state = filepath.Join(dir, "state.json")
	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer cancel()
	var last watchState
	delay := o.interval
	for {
		seq, err := syncPass(ctx, state, o.source, &last)
		if ctx.Err() != nil {
			if watch {
				return nil
			}
			return ctx.Err()
		}
		if err != nil {
			err = safeSyncError(err)
			if !watch || errors.Is(err, errBaseline) {
				return err
			}
			fmt.Fprintf(os.Stderr, "Sync held: %v. Retrying in %s.\n", err, delay)
		} else {
			if seq > 0 {
				fmt.Printf("Verified current revision %d.\n", seq)
			}
			if !watch {
				return nil
			}
			delay = o.interval
		}
		wait := delay
		if err == nil && !last.verified.IsZero() {
			wait = min(wait, max(0, time.Until(last.verified.Add(refreshPeriod))))
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		if err != nil {
			delay = min(2*delay, max(o.interval, 30*time.Minute))
		}
	}
}

// Filesystem errors may include private filenames. Report their cause only.
func safeSyncError(err error) error {
	var p *fs.PathError
	if errors.As(err, &p) {
		return fmt.Errorf("filesystem operation failed: %w", p.Err)
	}
	var l *os.LinkError
	if errors.As(err, &l) {
		return fmt.Errorf("filesystem operation failed: %w", l.Err)
	}
	var u *url.Error
	if errors.As(err, &u) {
		return errors.New("relay connection failed")
	}
	return err
}

func syncPass(ctx context.Context, state, source string, last *watchState) (seq uint64, err error) {
	if e := legacyPublicationAllowed(state); e != nil {
		return 0, e
	}
	var before vault.Owner
	if err = vault.Load(state, &before); errors.Is(err, os.ErrNotExist) {
		return 0, errBaseline
	}
	if err != nil {
		return 0, err
	}
	if _, err := os.Lstat(state + ".pending"); err == nil {
		// The tablet already signed this revision. Finish an interrupted commit
		// under the writer lock before spending time on a new local capture.
		if err := resumeSync(ctx, state, &before); err != nil {
			return 0, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	if before.Checkpoint == nil {
		return 0, errBaseline
	}
	stamp, err := library.InspectSource(ctx, source)
	if err != nil {
		return 0, err
	}
	if last.head == before.Checkpoint.ID() && last.epoch == before.Epoch &&
		time.Since(last.verified) < refreshPeriod && stamp.Equal(last.source) {
		return 0, nil
	}

	// Avoid copying and syncing all of My files to flash on each offline retry.
	// Publish checks the head again after capture while holding the writer lock.
	if err = library.CheckPublishCheckpoint(ctx, &before); err != nil {
		return 0, err
	}
	work := filepath.Dir(state) + ".sync-work"
	if err := checkWorkspace(source, work, stamp); err != nil {
		return 0, err
	}
	clear, err := reserveExport(work, before.Vault)
	if err != nil {
		return 0, err
	}
	var next watchState
	defer func() {
		err = errors.Join(err, clear())
		if err == nil && ctx.Err() == nil {
			*last = next
		}
	}()
	if pending, err := pendingProposal(filepath.Dir(state)); err != nil {
		return 0, err
	} else if pending != "" {
		return 0, fmt.Errorf("finish the interrupted import %s with the previous proxy before cutover", pending)
	}
	export := filepath.Join(work, "capture")
	verified, err := library.Capture(ctx, source, export)
	if err != nil {
		return 0, fmt.Errorf("verified capture: %w", err)
	}

	// The tablet remains available for enrollment during the entire local capture.
	// Check for competing publications after taking the normal writer lock.
	_, unlock, err := endpoint.StateLock(filepath.Dir(state), "proxy")
	if err != nil {
		return 0, err
	}
	defer unlock()
	if e := legacyPublicationAllowed(state); e != nil {
		return 0, e
	}
	var owner vault.Owner
	if err = vault.Load(state, &owner); err != nil {
		return 0, err
	}
	if owner.Vault != before.Vault || owner.Epoch != before.Epoch || owner.Checkpoint == nil || owner.Checkpoint.ID() != before.Checkpoint.ID() {
		return 0, errors.New("writer changed during capture; retry with its current checkpoint")
	}
	if err = library.Publish(ctx, &owner, state, export); err != nil {
		return 0, err
	}
	next = watchState{source: verified.Source, head: owner.Checkpoint.ID(), epoch: owner.Epoch, verified: time.Now()}
	return owner.Checkpoint.Sequence, nil
}

func legacyPublicationAllowed(state string) error {
	_, err := os.Lstat(filepath.Join(filepath.Dir(state), "native-enabled"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("built-in native sync now publishes this library")
}

func resumeSync(ctx context.Context, state string, owner *vault.Owner) error {
	_, unlock, err := endpoint.StateLock(filepath.Dir(state), "proxy")
	if err != nil {
		return err
	}
	defer unlock()
	if e := legacyPublicationAllowed(state); e != nil {
		return e
	}
	var current vault.Owner
	if err := vault.Load(state, &current); err != nil {
		return err
	}
	if err := library.ResumePublication(ctx, &current, state); err != nil {
		return err
	}
	*owner = current
	return nil
}

func within(dir, target string) bool {
	rel, err := filepath.Rel(dir, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func checkWorkspace(source, work string, stamp *library.SourceStamp) error {
	src, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	src, err = filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	stateDir := strings.TrimSuffix(work, ".sync-work")
	if within(src, work) || within(work, src) || within(src, stateDir) || within(stateDir, src) {
		return errors.New("native source, identity and sync workspace must be separate trees")
	}
	// Check each existing target/ancestor for a bind mount back into the source.
	for path := work; ; path = filepath.Dir(path) {
		info, err := os.Stat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && stamp.ContainsDirectory(info) {
			return errors.New("sync workspace aliases the native library")
		}
		if filepath.Dir(path) == path {
			break
		}
	}
	return endpoint.ProtectActiveLibrary(work)
}

// A dedicated sibling of the identity directory holds one export. Its written
// ownership marker and process lock allow the next pass to recover after a crash.
func reserveExport(work, vaultID string) (func() error, error) {
	if _, err := os.Lstat(work); errors.Is(err, os.ErrNotExist) {
		if err := createWorkspace(work, vaultID); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	id, err := endpoint.ReadFile(filepath.Join(work, "publisher"), 64, true)
	if err != nil || string(id) != vaultID {
		return nil, errors.New("sync workspace ownership could not be verified")
	}
	_, unlock, err := endpoint.StateLock(work, "scratch")
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(work)
	if err != nil {
		unlock()
		return nil, err
	}
	cleanup := func() error {
		err := root.RemoveAll("capture")
		root.Close()
		unlock()
		return err
	}
	if err = root.RemoveAll("capture"); err != nil {
		root.Close()
		unlock()
		return nil, err
	}
	return cleanup, nil
}

// Stage only the public ownership marker. A crash during initialization cannot
// expose an unmarked workspace at the final path or strand any notebook bytes.
func createWorkspace(work, vaultID string) error {
	parent := filepath.Dir(work)
	stage, err := os.MkdirTemp(parent, ".rmcsv-work-*")
	if err != nil {
		return err
	}
	marker := filepath.Join(stage, "publisher")
	published := false
	defer func() {
		if !published {
			_ = os.Remove(marker)
			_ = os.Remove(stage)
		}
	}()
	if err := endpoint.CreateFile(marker, []byte(vaultID)); err != nil {
		return err
	}
	if err := endpoint.RenameNewDirectory(stage, work); err != nil {
		if errors.Is(err, os.ErrExist) {
			// Another initializer won. The caller checks its marker and lock.
			return nil
		}
		return err
	}
	published = true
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
