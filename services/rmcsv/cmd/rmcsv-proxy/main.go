package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/vault"
)

const usage = `rmcsv-proxy • tablet vault publisher

  setup           [--url URL] [--reader-site URL] [--provision-file FILE] [--source NATIVE_DIR]
  account         --username NAME
  capture         --dest NEW_DIR [--source NATIVE_DIR]
  init            --url URL --provision-file FILE [--reader-site URL]
  link            [--site URL]
  publish         --source DIR [--remove-list FILE]
  sync            [--source NATIVE_DIR]
  watch           [--source NATIVE_DIR] [--interval 5m]
  screen          share the live tablet screen until Ctrl-C (requires rm-shot)
  changes          list encrypted requests awaiting tablet approval
  approve          --id REQUEST_ID [--yes] [--source NATIVE_DIR]
  reject           --id REQUEST_ID
  enroll          --reader-key PUBLIC_HEX --grant-file NEW_FILE
  rotate
  recovery-export --secret-file NEW_FILE --bundle-file NEW_FILE
  recovery-import --old-tablet-fenced --secret-file FILE --bundle-file FILE
  recovery-verify --old-tablet-fenced

Run setup to register the tablet, review its first backup and choose a website
username and password. Run setup again to resume with the same tablet identity.
For a previously configured login, use account --username NAME to keep its password.
Capture works offline without any vault state. Other commands accept --state-dir DIR.
Use one private identity directory per tablet vault.
Publish a reviewed export once before enabling sync or watch. Automatic sync reads
the native library, verifies a temporary copy, and publishes from the copy.
Publish from an immutable copy of the native library. To intentionally remove
entries, provide a JSON array of the exact missing relative paths.
Transfer enrollment files and public keys through an independently trusted channel.
Keep the offline recovery secret physically separate from its encrypted bundle.`

func main() { endpoint.Run("rmcsv-proxy", usage, run) }

type options struct {
	proposalID                                                                         string
	approveYes                                                                         bool
	interval                                                                           time.Duration
	stateDir, url, provision, source, dest, removals, readerKey, grant, secret, bundle string
	fenced                                                                             bool
	site, username                                                                     string
	panel                                                                              bool
}

func run(ctx context.Context, name string, args []string) error {
	var o options
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	if name != "capture" {
		fs.StringVar(&o.stateDir, "state-dir", "", "private tablet identity directory")
	}
	if name == "capture" || name == "sync" || name == "watch" || name == "setup" || name == "approve" {
		fs.StringVar(&o.source, "source", "/home/root/.local/share/remarkable/xochitl", "native library to copy and independently verify")
	}
	switch name {
	case "capture", "sync", "watch":
		if name == "capture" {
			fs.StringVar(&o.dest, "dest", "", "new private directory outside the native library")
		}
		if name == "watch" {
			fs.DurationVar(&o.interval, "interval", 5*time.Minute, "time between local metadata checks")
		}
	case "changes", "screen":
	case "approve", "reject":
		fs.StringVar(&o.proposalID, "id", "", "opaque request ID from changes")
		if name == "approve" {
			fs.BoolVar(&o.approveYes, "yes", false, "approve this exact request without an interactive prompt")
		}
	case "link":
		fs.StringVar(&o.site, "site", "", "reader website (defaults to the saved site or relay URL)")
		fs.BoolVar(&o.panel, "panel", false, "communicate with the local tablet settings panel")
	case "account":
		fs.StringVar(&o.username, "username", "", "website username for this vault")
	case "init", "setup":
		fs.StringVar(&o.site, "reader-site", "", "reader website for on-tablet linking (defaults to the relay URL)")
		fs.StringVar(&o.url, "url", "", "relay HTTPS URL (HTTP accepts localhost or numeric loopback)")
		fs.StringVar(&o.provision, "provision-file", "", "private file containing the relay provisioning credential")
	case "publish":
		fs.StringVar(&o.source, "source", "", "immutable local export of the tablet's native library")
		fs.StringVar(&o.removals, "remove-list", "", "optional JSON array authorizing exact removals")
	case "enroll":
		fs.StringVar(&o.readerKey, "reader-key", "", "reader public key verified directly with its owner")
		fs.StringVar(&o.grant, "grant-file", "", "new encrypted grant file for this reader")
	case "rotate":
	case "recovery-verify":
		fs.BoolVar(&o.fenced, "old-tablet-fenced", false, "confirm the previous writer is permanently offline")
	case "recovery-export", "recovery-import":
		fs.StringVar(&o.secret, "secret-file", "", "offline recovery secret file")
		fs.StringVar(&o.bundle, "bundle-file", "", "encrypted recovery bundle file")
		if name == "recovery-import" {
			fs.BoolVar(&o.fenced, "old-tablet-fenced", false, "confirm the previous writer has been taken offline permanently")
		}
	default:
		return fmt.Errorf("unknown command %q; run rmcsv-proxy help", name)
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected positional argument; use --help for command options")
	}
	if name == "screen" {
		state, err := endpoint.StateFile(o.stateDir, "proxy")
		if err != nil {
			return err
		}
		var owner vault.Owner
		if err = vault.Load(state, &owner); err != nil {
			return err
		}
		if err = owner.Validate(); err != nil {
			return err
		}
		fmt.Println("Screen sharing is enabled for signed-in readers. Press Ctrl-C to stop.")
		return library.ShareScreen(ctx, &owner, captureScreen)
	}
	if name == "sync" || name == "watch" {
		return automatic(ctx, o, name == "watch")
	}
	if name == "capture" {
		if o.dest == "" {
			return errors.New("capture requires --dest")
		}
		if err := endpoint.ProtectActiveLibrary(o.dest); err != nil {
			return err
		}
		summary, err := library.Capture(ctx, o.source, o.dest)
		if err != nil {
			return fmt.Errorf("capture did not complete: %w", err)
		}
		fmt.Printf("Verified %d files, %d directories, %d bytes. Review the export before publishing.\n", summary.Files, summary.Directories, summary.Bytes)
		return nil
	}
	if name == "setup" {
		if err := checkSetupPaths(o); err != nil {
			return err
		}
	}
	state, unlock, err := endpoint.StateLock(o.stateDir, "proxy")
	if err != nil {
		return err
	}
	defer unlock()
	switch name {
	case "setup", "publish", "rotate", "recovery-import", "recovery-verify":
		if pending, err := pendingProposal(filepath.Dir(state)); err != nil {
			return err
		} else if pending != "" {
			return fmt.Errorf("finish applying pending change %s before %s", pending, name)
		}
	}
	switch name {
	case "setup":
		return setup(ctx, state, o)
	case "init":
		return initialize(ctx, state, o)
	case "recovery-import":
		return importRecovery(state, o)
	}

	var owner vault.Owner
	if err := vault.Load(state, &owner); err != nil {
		return err
	}
	if err := owner.Validate(); err != nil {
		return err
	}
	if name != "publish" {
		if err := endpoint.Missing(state + ".pending"); err != nil {
			return fmt.Errorf("check pending publication before %s (retry publish with the same source): %w", name, err)
		}
	}
	switch name {
	case "changes":
		return listChanges(ctx, &owner)
	case "approve":
		return approveChange(ctx, &owner, state, o)
	case "reject":
		if o.proposalID == "" {
			return errors.New("supply the exact pending ID with --id")
		}
		pending, err := pendingProposal(filepath.Dir(state))
		if err != nil {
			return err
		}
		if pending == o.proposalID {
			if err := discardUnstartedChange(filepath.Dir(state)); err != nil {
				return err
			}
		}
		if err := library.RetireProposal(ctx, &owner, o.proposalID); err != nil {
			return err
		}
		fmt.Println("Request removed from the tablet inbox.")
		return nil
	case "account":
		if o.username == "" {
			return errors.New("supply the username with --username NAME")
		}
		if err := library.BindWebsiteUsername(ctx, &owner, state, o.username); err != nil {
			return safeSyncError(err)
		}
		fmt.Printf("Linked website username %s. Use your existing website password, or run setup to choose one.\n", owner.Username)
		return nil
	case "link":
		return linkBrowser(ctx, &owner, o.site, o.panel)
	case "publish":
		if o.source == "" {
			return errors.New("publish requires --source")
		}
		if err := checkSource(o.source, state); err != nil {
			return err
		}
		if o.removals == "" {
			err = library.Publish(ctx, &owner, state, o.source)
		} else {
			var b []byte
			b, err = endpoint.ReadFile(o.removals, 8<<20, false)
			if err == nil {
				var paths []string
				if json.Unmarshal(b, &paths) != nil || paths == nil {
					return errors.New("--remove-list must contain a JSON array of relative paths")
				}
				err = library.PublishWithRemovals(ctx, &owner, state, o.source, paths)
			}
		}
		if err != nil {
			return err
		}
		fmt.Printf("Verified current revision %d.\n", owner.Checkpoint.Sequence)
	case "enroll":
		if o.readerKey == "" || o.grant == "" {
			return errors.New("enroll requires --reader-key and --grant-file")
		}
		if err := endpoint.ProtectActiveLibrary(o.grant); err != nil {
			return err
		}
		grant, err := owner.Grant(o.readerKey)
		if err != nil {
			return err
		}
		if err := vault.Create(o.grant, grant); err != nil {
			return err
		}
		fmt.Printf("Reader grant created. Verify this tablet identity independently: %s\n", owner.Vault)
	case "rotate":
		if err := owner.Rotate(); err != nil {
			return err
		}
		if err := vault.Save(state, &owner); err != nil {
			return err
		}
		fmt.Println("New encryption epoch saved. Publish, then issue fresh grants to the readers you still authorize.")
	case "recovery-verify":
		if !o.fenced {
			return errors.New("confirm the old writer is permanently offline with --old-tablet-fenced")
		}
		if err := library.ReconcileRecovered(ctx, &owner, state); err != nil {
			return err
		}
		fmt.Printf("Verified recovered writer at revision %d.\n", owner.Checkpoint.Sequence)
	case "recovery-export":
		return exportRecovery(&owner, o)
	}
	return nil
}

func initialize(ctx context.Context, state string, o options) error {
	if o.url == "" || o.provision == "" {
		return errors.New("init requires --url and --provision-file")
	}
	token, err := endpoint.ReadFile(o.provision, 8192, true)
	if err != nil {
		return err
	}
	credential := strings.TrimSpace(string(token))
	if credential == "" {
		return errors.New("provisioning credential is empty")
	}
	var owner vault.Owner
	err = vault.Load(state, &owner)
	fresh := errors.Is(err, os.ErrNotExist)
	if fresh {
		if err := endpoint.Missing(state + ".pending"); err != nil {
			return errors.New("writer state is missing beside a publication journal; recover the original writer identity first")
		}
		created, err := vault.NewOwner(o.url)
		if err != nil {
			return err
		}
		owner = *created
	} else if err != nil {
		return err
	}
	if err := owner.Validate(); err != nil {
		return err
	}
	if owner.URL != strings.TrimRight(o.url, "/") {
		return errors.New("existing state belongs to a different relay")
	}
	site, err := readerAddress(&owner, o.site)
	if err != nil {
		return err
	}
	if fresh {
		owner.ReaderSite = site
		if err := vault.Create(state, &owner); err != nil {
			return err
		}
	}
	if err := library.Register(ctx, &owner, credential); err != nil {
		return fmt.Errorf("tablet identity saved; retry init with the same state and relay: %w", err)
	}
	if owner.ReaderSite != site {
		owner.ReaderSite = site
		if err := vault.Save(state, &owner); err != nil {
			return err
		}
	}
	fmt.Printf("Tablet vault identity: %s\n", owner.Vault)
	return nil
}

func checkSource(dir, state string) error {
	resolved := func(p string) (string, error) {
		a, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(a)
	}
	src, err := resolved(dir)
	if err != nil {
		return err
	}
	identity, err := resolved(filepath.Dir(state))
	if err != nil {
		return err
	}
	if within(src, identity) || within(identity, src) {
		return errors.New("the source and private identity directory must be separate trees")
	}
	if native, err := resolved("/home/root/.local/share/remarkable/xochitl"); err == nil && (within(src, native) || within(native, src)) {
		return errors.New("create an immutable export first; the active xochitl library cannot be used as a publish source")
	}
	return nil
}

func kitPaths(o options) error {
	if o.bundle == "" || o.secret == "" {
		return errors.New("supply both --bundle-file and --secret-file")
	}
	// Check both parent directories before creating either half. Different path
	// strings can still designate the same output through a symlink or bind mount.
	bundleDir, err := os.Stat(filepath.Dir(o.bundle))
	if err != nil {
		return err
	}
	secretDir, err := os.Stat(filepath.Dir(o.secret))
	if err != nil {
		return err
	}
	if !bundleDir.IsDir() || !secretDir.IsDir() {
		return errors.New("recovery files require existing output directories")
	}
	if os.SameFile(bundleDir, secretDir) && filepath.Base(o.bundle) == filepath.Base(o.secret) {
		return errors.New("bundle and recovery secret require separate files")
	}
	return nil
}

func exportRecovery(owner *vault.Owner, o options) error {
	if err := kitPaths(o); err != nil {
		return err
	}
	for _, path := range []string{o.bundle, o.secret} {
		if err := endpoint.ProtectActiveLibrary(path); err != nil {
			return err
		}
		if err := endpoint.Missing(path); err != nil {
			return err
		}
	}
	secret, bundle, err := vault.PackRecovery(owner)
	if err != nil {
		return err
	}
	defer clear(secret)
	if err := endpoint.CreateFile(o.bundle, bundle); err != nil {
		return err
	}
	if err := endpoint.CreateFile(o.secret, secret); err != nil {
		return fmt.Errorf("encrypted bundle created, but its secret could not be saved; generate a new kit with fresh paths: %w", err)
	}
	if owner.Checkpoint == nil {
		fmt.Println("Tablet identity kit written. Export a new recovery kit after the first backup to include its signed revision.")
	} else {
		fmt.Printf("Recovery kit written with the signed checkpoint for revision %d.\n", owner.Checkpoint.Sequence)
	}
	fmt.Println("Store the secret separately and retain an independent copy of the encrypted library.")
	return nil
}

func importRecovery(state string, o options) error {
	if !o.fenced {
		return errors.New("take the former tablet writer offline permanently, then confirm --old-tablet-fenced")
	}
	if err := kitPaths(o); err != nil {
		return err
	}
	if err := endpoint.Missing(state); err != nil {
		return err
	}
	if err := endpoint.Missing(state + ".pending"); err != nil {
		return err
	}
	secret, err := endpoint.ReadFile(o.secret, 32, true)
	if err != nil {
		return err
	}
	defer clear(secret)
	bundle, err := endpoint.ReadFile(o.bundle, vault.MaxCiphertext, false)
	if err != nil {
		return err
	}
	owner, err := vault.UnpackRecovery(secret, bundle)
	if err != nil {
		return err
	}
	if err := owner.Validate(); err != nil {
		return err
	}
	if err := vault.Create(state, owner); err != nil {
		return err
	}
	fmt.Printf("Recovered tablet vault identity: %s\n", owner.Vault)
	return nil
}
