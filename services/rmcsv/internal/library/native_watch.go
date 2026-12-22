package library

import (
	"context"
	"errors"
	"strings"

	"rmcsv/internal/vault"
	"rmcsv/internal/wire"
)

func WaitForNativeChanges(ctx context.Context, owner *vault.Owner, cursor string) (string, error) {
	next, err := WaitForNativeQueue(ctx, owner, cursor)
	return next.Cursor, err
}

// NativeQueue contains a long-poll cursor and, for empty All-share queues
// on supporting relays, the selection digest and signed checkpoint ID.
// Hints never authorize a publication or replace a local checkpoint.
type NativeQueue struct {
	Cursor, Selection, Head string
}

func WaitForNativeQueue(ctx context.Context, owner *vault.Owner, cursor string) (NativeQueue, error) {
	if !wire.ValidID(cursor) {
		return NativeQueue{}, errors.New("invalid change cursor")
	}
	b, _, err := request(ctx, &owner.Access, owner.WriteToken, "GET", "/proposals/watch/"+cursor, nil, 3*64+2)
	if err != nil {
		return NativeQueue{}, err
	}
	id, details, extended := strings.Cut(string(b), ":")
	next := NativeQueue{Cursor: id}
	if extended {
		next.Selection, next.Head, _ = strings.Cut(details, ":")
	}
	if !wire.ValidID(id) || (extended && (!wire.ValidID(next.Selection) || !wire.ValidID(next.Head))) {
		return NativeQueue{}, errors.New("invalid change cursor from relay")
	}
	return next, nil
}
