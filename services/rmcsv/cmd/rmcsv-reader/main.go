package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"

	"rmcsv/internal/browser"
	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/vault"
)

const usage = `rmcsv-reader • independently installed read-only vault client

  init
  public
  accept  --grant-file FILE --vault TABLET_ID
  browse
  catalog
  list
  export --id DOCUMENT_ID --out NEW_FILE.rmdoc
  restore --dest NEW_DIRECTORY [--revision N]

Each command accepts --state-dir DIR. Use a private directory for each identity.
Confirm the tablet's vault ID independently when accepting a grant.
Restore writes the entire verified native tree to a new local directory.`

func main() { endpoint.Run("rmcsv-reader", usage, run) }

func run(ctx context.Context, name string, args []string) error {
	var dir, grantFile, pin, dest, id string
	var revision uint64
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&dir, "state-dir", "", "private reader identity directory")
	switch name {
	case "init", "public", "list", "catalog", "browse":
	case "accept":
		fs.StringVar(&grantFile, "grant-file", "", "encrypted grant received from the tablet")
		fs.StringVar(&pin, "vault", "", "tablet vault identity verified through an independent channel")
	case "export":
		fs.StringVar(&id, "id", "", "native document ID from catalog")
		fs.StringVar(&dest, "out", "", "new local .rmdoc file")
	case "restore":
		fs.StringVar(&dest, "dest", "", "new directory for the verified library")
		fs.Func("revision", "specific signed historical revision (omit for latest)", func(v string) error {
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil || n == 0 {
				return errors.New("revision must be a positive integer")
			}
			revision = n
			return nil
		})
	default:
		return fmt.Errorf("unknown command %q; run rmcsv-reader help", name)
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected positional argument; use --help for command options")
	}
	state, unlock, err := endpoint.StateLock(dir, "reader")
	if err != nil {
		return err
	}
	defer unlock()
	var reader vault.Reader
	err = vault.Load(state, &reader)
	if name == "init" && errors.Is(err, os.ErrNotExist) {
		created, err := vault.NewReader()
		if err != nil {
			return err
		}
		if err := vault.Create(state, created); err != nil {
			return err
		}
		reader = *created
	} else if err != nil {
		return err
	}
	switch name {
	case "init", "public":
		pub, err := reader.PublicKey()
		if err != nil {
			return err
		}
		fmt.Printf("%s\n", pub)
	case "accept":
		if pin == "" || grantFile == "" {
			return errors.New("accept requires --grant-file and the independently verified --vault identity")
		}
		var grant vault.Grant
		if err := vault.Load(grantFile, &grant); err != nil {
			return err
		}
		if err := library.AcceptReaderGrant(ctx, &reader, &grant, pin); err != nil {
			return err
		}
		if err := vault.Save(state, &reader); err != nil {
			return err
		}
		revision := reader.Checkpoint.Sequence
		if reader.GrantFloor != nil {
			revision = max(revision, reader.GrantFloor.Sequence)
		}
		fmt.Printf("Reader enrolled at revision %d.\n", revision)
	case "list", "restore", "catalog", "export", "browse":
		if reader.Access == nil {
			return errors.New("accept a tablet grant before reading the library")
		}
		if err := reader.Access.Validate(); err != nil {
			return err
		}
		if name == "browse" {
			return browser.Serve(ctx, reader.Access, func(h *vault.Head) error { return saveCheckpoint(state, &reader, h) }, os.Stdout)
		}
		var paths []string
		var docs []library.Document
		var head *vault.Head
		switch name {
		case "list":
			paths, head, err = library.List(ctx, reader.Access)
		case "catalog":
			docs, head, err = library.Catalog(ctx, reader.Access)
		case "export":
			if id == "" || dest == "" {
				return errors.New("export requires --id and --out")
			}
			if err := endpoint.ProtectActiveLibrary(dest); err != nil {
				return err
			}
			if err := endpoint.Missing(dest); err != nil {
				return err
			}
			head, err = library.ExportDocument(ctx, reader.Access, id, dest)
		case "restore":
			if dest == "" {
				return errors.New("restore requires --dest")
			}
			if err := endpoint.ProtectActiveLibrary(dest); err != nil {
				return err
			}
			if err := endpoint.Missing(dest); err != nil {
				return err
			}
			if revision == 0 {
				head, err = library.Restore(ctx, reader.Access, dest)
			} else {
				head, err = library.RestoreRevision(ctx, reader.Access, dest, revision)
				if err == nil {
					fmt.Printf("Restored historical revision %d.\n", head.Sequence)
				}
				return err
			}
		}
		if err != nil {
			return err
		}
		if err := saveCheckpoint(state, &reader, head); err != nil {
			return fmt.Errorf("could not persist the verified checkpoint: %w", err)
		}
		switch name {
		case "list":
			for _, path := range paths {
				fmt.Printf("%q\n", path)
			}
		case "catalog":
			return json.NewEncoder(os.Stdout).Encode(docs)
		case "export":
			fmt.Printf("Exported document from revision %d.\n", head.Sequence)
		case "restore":
			fmt.Printf("Restored revision %d.\n", head.Sequence)
		}
	}
	return nil
}

func saveCheckpoint(state string, reader *vault.Reader, head *vault.Head) error {
	if reader.GrantFloor == nil && reader.Checkpoint.ID() == head.ID() {
		return nil
	}
	// Keep the in-memory browser pin unchanged until persistence succeeds.
	advanced := *reader.Access
	advanced.Checkpoint = head
	advanced.GrantFloor = nil
	next := *reader
	next.Access = &advanced
	if err := vault.Save(state, &next); err != nil {
		return err
	}
	*reader.Access = advanced
	return nil
}
