package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"rmcsv/internal/library"
	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

type tabletProposal struct {
	Version   int      `json:"version"`
	Base      string   `json:"base"`
	Action    string   `json:"action"`
	Document  string   `json:"document,omitempty"`
	Folder    string   `json:"folder,omitempty"`
	Parent    string   `json:"parent,omitempty"`
	Name      string   `json:"name,omitempty"`
	Format    string   `json:"format,omitempty"`
	DependsOn []string `json:"dependsOn,omitempty"`
	Created   int64    `json:"created,omitempty"`
	Favorite  *bool    `json:"favorite,omitempty"`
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
	if p.Folder != "" {
		newItem := p.Action == "folder" || (p.Action == "upload" && (p.Format == "pdf" || p.Format == "epub"))
		if !newItem || p.Parent != "" || len(p.DependsOn) != 0 || !wire.ValidMCPFolder(p.Folder) {
			return p, nil, invalid
		}
	}
	if len(p.DependsOn) > 32 {
		return p, nil, invalid
	}
	for _, id := range p.DependsOn {
		if !wire.ValidID(id) {
			return p, nil, invalid
		}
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
		if p.Folder != "" {
			parent = p.Folder
		} else if parent == "" {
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
		fmt.Println("No pending website changes.")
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
