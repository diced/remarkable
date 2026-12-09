package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/library"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

type tabletProposal struct {
	Version  int    `json:"version"`
	Base     string `json:"base"`
	Action   string `json:"action"`
	Document string `json:"document,omitempty"`
	Parent   string `json:"parent,omitempty"`
	Name     string `json:"name,omitempty"`
	Format   string `json:"format,omitempty"`
	Favorite *bool  `json:"favorite,omitempty"`
}

func decodeProposal(plain []byte) (tabletProposal, []byte, error) {
	var p tabletProposal
	invalid := errors.New("invalid encrypted request header or file")
	if len(plain) < 4 {
		return p, nil, invalid
	}
	n := int(binary.BigEndian.Uint32(plain))
	if n <= 0 || n > wire.MaxProposalHeader || n > len(plain)-4 {
		return p, nil, invalid
	}
	data := plain[4+n:]
	if json.Unmarshal(plain[4:4+n], &p) != nil || p.Version != 1 || p.Base == "" || len(data) > wire.MaxProposalFile || len(p.Name) > 1024 || len(p.Document) > 36 || len(p.Parent) > 36 {
		return p, nil, invalid
	}
	if p.Action == "upload" {
		if (p.Format != "pdf" && p.Format != "epub" && p.Format != "rmdoc") || len(data) == 0 {
			return p, nil, invalid
		}
	} else if len(data) != 0 {
		return p, nil, invalid
	}
	switch p.Action {
	case "folder", "rename", "move", "trash", "restore", "upload":
	case "favorite":
		if p.Favorite == nil {
			return p, nil, invalid
		}
	default:
		return p, nil, invalid
	}
	return p, data, nil
}

func describeProposal(p tabletProposal, n int) string {
	details := []string{p.Action}
	if p.Document != "" {
		details = append(details, fmt.Sprintf("document=%q", p.Document))
	}
	if p.Name != "" {
		details = append(details, fmt.Sprintf("name=%q", p.Name))
	}
	if p.Parent != "" || p.Action == "move" || p.Action == "restore" || p.Action == "folder" || p.Action == "upload" {
		parent := p.Parent
		if parent == "" {
			parent = "My files"
		}
		details = append(details, fmt.Sprintf("parent=%q", parent))
	}
	if p.Favorite != nil {
		details = append(details, fmt.Sprintf("favorite=%t", *p.Favorite))
	}
	if p.Format != "" {
		details = append(details, fmt.Sprintf("format=%q", p.Format))
	}
	if n != 0 {
		details = append(details, fmt.Sprintf("bytes=%d", n))
	}
	return strings.Join(details, " ")
}

func listChanges(ctx context.Context, o *vault.Owner) error {
	ids, err := library.PendingProposals(ctx, o)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		fmt.Println("No changes awaiting approval.")
		return nil
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		plain, err := library.ReadProposal(ctx, o, id)
		if err != nil {
			fmt.Printf("%s  unavailable: %s\n", id, safeSyncError(err))
			continue
		}
		p, data, err := decodeProposal(plain)
		if err != nil {
			fmt.Printf("%s  invalid request\n", id)
		} else {
			fmt.Printf("%s  %s\n", id, describeProposal(p, len(data)))
		}
		clear(plain)
	}
	return nil
}

func approveChange(ctx context.Context, o *vault.Owner, state string, opts options) (err error) {
	id := opts.proposalID
	if _, err := wire.DecodeID(id); err != nil {
		return errors.New("supply the exact pending ID with --id")
	}
	work := filepath.Dir(state)
	pending, err := pendingProposal(work)
	if err != nil {
		return err
	}
	if pending != "" && pending != id {
		return fmt.Errorf("finish applying pending change %s first", pending)
	}
	applied, err := proposalApplied(work, id)
	if err != nil {
		return err
	}
	if applied {
		if pending == id {
			if err := finishChangeJournal(changeRoot(work)); err != nil {
				return err
			}
		}
		return library.RetireProposal(ctx, o, id)
	}
	plain, err := library.ReadProposal(ctx, o, id)
	if err != nil {
		return err
	}
	defer clear(plain)
	p, data, err := decodeProposal(plain)
	if err != nil {
		return err
	}
	fmt.Printf("%s  %s\n", id, describeProposal(p, len(data)))
	if !opts.approveYes {
		fmt.Print("Apply this change to My files? [y/N] ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil || !strings.EqualFold(strings.TrimSpace(line), "y") {
			return errors.New("approval cancelled; request remains pending")
		}
	}
	expected, err := library.ProposalBaseline(ctx, o, p.Base)
	if err != nil {
		return err
	}
	// All saved writer identities for the same native directory share this lock.
	// The tablet importer separately verifies the stock app is offline before writes.
	source, err := filepath.Abs(opts.source)
	if err != nil {
		return err
	}
	canonical, err := filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	if canonical != source || filepath.Dir(source) == source {
		return errors.New("use the canonical native library directory")
	}
	release, err := endpoint.LockLibraryChanges(source)
	if err != nil {
		return err
	}
	defer release()
	stamp, err := library.InspectSource(ctx, source)
	if err != nil {
		return err
	}
	scratch := work + ".sync-work"
	if err = checkWorkspace(source, scratch, stamp); err != nil {
		return err
	}
	clearScratch, err := reserveExport(scratch, o.Vault)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, clearScratch()) }()
	if err = applyTabletProposal(source, work, id, p, data, expected); err != nil {
		return err
	}
	if err = library.RetireProposal(ctx, o, id); err != nil {
		return fmt.Errorf("change applied on tablet; retry approval to acknowledge it: %w", err)
	}
	fmt.Println("Change applied to My files. Run sync or allow watch to publish it.")
	return nil
}
