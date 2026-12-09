package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/vault"
)

// No directory should be created inside the source when testing a new profile.
func checkSetupPaths(o options) error {
	state, err := endpoint.StateFile(o.stateDir, "proxy")
	if err != nil {
		return err
	}
	// An existing profile can enroll from its checkpoint even with My files offline.
	if _, err := os.Lstat(state); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	source, err := filepath.Abs(o.source)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(source)
	if err == nil {
		source = resolved
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(state)
	// Resolve the closest existing ancestor even for a new identity.
	parent := dir
	for {
		resolved, err = filepath.EvalSymlinks(parent)
		if err == nil {
			suffix, err := filepath.Rel(parent, dir)
			if err != nil {
				return err
			}
			dir = filepath.Join(resolved, suffix)
			break
		}
		if !errors.Is(err, os.ErrNotExist) || parent == filepath.Dir(parent) {
			return err
		}
		parent = filepath.Dir(parent)
	}
	if within(source, dir) || within(dir, source) {
		return errors.New("choose an identity directory outside the native library")
	}
	return nil
}

type setupInput struct {
	ctx   context.Context
	lines *bufio.Reader
}

func (in setupInput) ask(message string) (string, error) {
	if err := in.ctx.Err(); err != nil {
		return "", err
	}
	if _, err := fmt.Fprint(os.Stdout, message); err != nil {
		return "", err
	}
	type response struct {
		line string
		err  error
	}
	ch := make(chan response, 1)
	go func() {
		line, err := in.lines.ReadSlice('\n')
		if err != nil {
			clear(line)
			ch <- response{err: errors.New("setup input ended or exceeded its length limit; run setup again to resume")}
			return
		}
		value := strings.TrimSuffix(string(line), "\n")
		clear(line)
		ch <- response{line: value}
	}()
	select {
	case <-in.ctx.Done():
		return "", in.ctx.Err()
	case reply := <-ch:
		return reply.line, reply.err
	}
}

var errHiddenInput = errors.New("hidden input needs an interactive terminal with stty; use ssh -t when connecting remotely")

// stty is provided by the tablet shell. Restore the original terminal settings
// on every exit, including cancel and failed reads. Never fall back to echo.
func (in setupInput) hidden(message string) (text string, err error) {
	stty := func(args ...string) ([]byte, error) {
		cmd := exec.Command("stty", args...)
		cmd.Stdin = os.Stdin
		return cmd.Output()
	}
	original, err := stty("-g")
	if err != nil || len(original) == 0 {
		return "", errHiddenInput
	}
	if _, err := stty("-echo"); err != nil {
		return "", errHiddenInput
	}
	defer func() {
		_, restore := stty(strings.TrimSpace(string(original)))
		fmt.Println()
		err = errors.Join(err, restore)
	}()
	return in.ask(message)
}

func (in setupInput) provision(file string) (string, error) {
	if file == "" {
		token, err := in.hidden("Provisioning token (hidden), or Enter to use a private file: ")
		if err != nil && !errors.Is(err, errHiddenInput) {
			return "", err
		}
		if token = strings.TrimSpace(token); token != "" {
			return token, nil
		}
		file, err = in.ask("Path to the private provisioning token file: ")
		if err != nil {
			return "", err
		}
	}
	data, err := endpoint.ReadFile(strings.TrimSpace(file), 8192, true)
	if err != nil {
		return "", errors.New("could not read the provisioning token from a private regular file (mode 0600 or 0400)")
	}
	defer clear(data)
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("the provisioning token is empty")
	}
	return token, nil
}

func (in setupInput) bindUsername(ctx context.Context, owner *vault.Owner, state string) error {
	if owner.Username != "" {
		return library.BindWebsiteUsername(ctx, owner, state, owner.Username)
	}
	for {
		username, err := in.ask("Choose your website username: ")
		if err != nil {
			return err
		}
		err = library.BindWebsiteUsername(ctx, owner, state, username)
		if !errors.Is(err, library.ErrInvalidUsername) && !errors.Is(err, library.ErrUsernameUnavailable) {
			return err
		}
		fmt.Println(err)
	}
}

func printWebsiteLogin(owner *vault.Owner) {
	if owner.ReaderSite != "" {
		fmt.Printf("Sign in at %s with username %s and your website password.\n", owner.ReaderSite, owner.Username)
	} else {
		fmt.Printf("Sign in to your reader website with username %s and your website password.\n", owner.Username)
	}
}

func (in setupInput) passphrase() (string, error) {
	fmt.Println("Use five or six randomly chosen words, with at least 16 characters in total.")
	for {
		passphrase, err := in.hidden("Choose your website password (hidden): ")
		if err != nil {
			return "", err
		}
		if err := library.ValidatePassphrase(passphrase); err != nil {
			fmt.Println(err)
			continue
		}
		repeat, err := in.hidden("Confirm your website password (hidden): ")
		if err != nil {
			return "", err
		}
		if passphrase == repeat {
			return passphrase, nil
		}
		fmt.Println("The entries differed. Try again.")
	}
}

func setup(parent context.Context, state string, o options) error {
	ctx, cancel := signal.NotifyContext(parent, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	in := setupInput{ctx, bufio.NewReaderSize(os.Stdin, 8193)}
	var owner vault.Owner
	err := vault.Load(state, &owner)
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return err
	}
	if fresh {
		if err := endpoint.Missing(state + ".pending"); err != nil {
			return errors.New("writer state is missing beside an existing journal; recover the writer identity first")
		}
		if o.url == "" {
			o.url, err = in.ask("Encrypted storage relay URL: ")
			if err != nil {
				return err
			}
		}
		writer, err := vault.NewOwner(strings.TrimSpace(o.url))
		if err != nil {
			return err
		}
		owner = *writer
	} else if o.url != "" && owner.URL != strings.TrimRight(o.url, "/") {
		return errors.New("the saved tablet profile belongs to a different relay")
	}

	site := o.site
	if site == "" {
		site = owner.ReaderSite
	}
	if site != "" {
		reader, err := library.ReaderSite(site, owner.URL)
		if err != nil {
			return err
		}
		if saved := owner.ReaderSite; saved != "" {
			if site != saved {
				root := reader.EscapedPath() == "" || reader.EscapedPath() == "/"
				if !root || strings.TrimSuffix(site, "/") != strings.TrimSuffix(saved, "/") {
					return errors.New("the saved tablet profile uses a different reader website")
				}
			}
			site = saved
		} else {
			site = reader.String()
		}
	}
	if fresh {
		owner.ReaderSite = site
		if err := vault.Create(state, &owner); err != nil {
			return err
		}
	} else if owner.ReaderSite != site {
		owner.ReaderSite = site
		if err := vault.Save(state, &owner); err != nil {
			return err
		}
	}
	if err := library.ResumePublication(ctx, &owner, state); err != nil {
		return fmt.Errorf("resume the saved publication: %w", safeSyncError(err))
	}
	if owner.Checkpoint == nil {
		registered := false
		if !fresh {
			registered, err = library.CheckRegistration(ctx, &owner)
			if err != nil {
				return safeSyncError(err)
			}
		}
		if !registered {
			token, err := in.provision(o.provision)
			if err != nil {
				return err
			}
			if err := library.Register(ctx, &owner, token); err != nil {
				return fmt.Errorf("registration incomplete; run setup again to resume: %w", safeSyncError(err))
			}
		}
	}
	if owner.Checkpoint == nil || owner.Checkpoint.Sequence <= owner.RotatedAt {
		if err := reviewSetupCapture(ctx, in, &owner, state, o.source); err != nil {
			return safeSyncError(err)
		}
	}
	if err := in.bindUsername(ctx, &owner, state); err != nil {
		return safeSyncError(err)
	}
	if !fresh {
		fmt.Println("Choosing a different password replaces the current website login for this tablet.")
	}
	confirmReuse := func() (bool, error) {
		fmt.Println("Anyone who knows this password from before key rotation will regain access to new backups.")
		reply, err := in.ask("Reuse the previous password? [y/N] ")
		reply = strings.TrimSpace(reply)
		return strings.EqualFold(reply, "y") || strings.EqualFold(reply, "yes"), err
	}
	for {
		passphrase, err := in.passphrase()
		if err != nil {
			return err
		}
		fmt.Println("Saving your encrypted website login…")
		err = library.SavePassphraseLogin(ctx, &owner, passphrase, confirmReuse)
		if errors.Is(err, library.ErrChooseNewPassword) {
			fmt.Println(err)
			continue
		}
		if err != nil {
			return safeSyncError(err)
		}
		break
	}
	printWebsiteLogin(&owner)
	return nil
}

func reviewSetupCapture(ctx context.Context, in setupInput, owner *vault.Owner, state, source string) (err error) {
	// A resumed setup may have an obsolete checkpoint or an unreachable relay.
	// Check before copying My files. Publication checks again after user review.
	if err := library.CheckPublishCheckpoint(ctx, owner); err != nil {
		return err
	}
	stamp, err := library.InspectSource(ctx, source)
	if err != nil {
		return err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(state))
	if err != nil {
		return err
	}
	work := dir + ".sync-work"
	if err := checkWorkspace(source, work, stamp); err != nil {
		return err
	}
	cleanup, err := reserveExport(work, owner.Vault)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cleanup()) }()
	export := filepath.Join(work, "capture")
	fmt.Println("Making and verifying a private copy of My files…")
	summary, err := library.Capture(ctx, source, export)
	if err != nil {
		return err
	}
	fmt.Printf("Verified %d native files in %d directories (%d bytes), including page data and thumbnails. You can inspect the copy at %q now.\n", summary.Files, summary.Directories, summary.Bytes, export)
	consent, err := in.ask("Publish this verified backup? [y/N] ")
	if err != nil {
		return err
	}
	consent = strings.TrimSpace(consent)
	if !strings.EqualFold(consent, "yes") && !strings.EqualFold(consent, "y") {
		return errors.New("publication canceled; run setup again when ready")
	}
	fmt.Println("Encrypting and publishing the verified backup…")
	lastUpdate := time.Now()
	report := func(progress library.PublishProgress) {
		if !progress.Signing && time.Since(lastUpdate) < 5*time.Second {
			return
		}
		lastUpdate = time.Now()
		const mib = 1024 * 1024
		fmt.Printf("Verified %d/%d files against the relay (%.1f/%.1f MiB).\n",
			progress.Files, summary.Files, float64(progress.Bytes)/mib, float64(summary.Bytes)/mib)
		if progress.Signing {
			fmt.Println("Signing the revision and confirming it with the relay…")
		}
	}
	if err := library.PublishWithProgress(ctx, owner, state, export, nil, report); err != nil {
		return err
	}
	fmt.Printf("Published and verified revision %d.\n", owner.Checkpoint.Sequence)
	return nil
}
