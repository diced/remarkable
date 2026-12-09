package library

import (
	"context"
	"errors"
	"rmcsv/internal/vault"
)

func WaitForNativeChanges(ctx context.Context, owner *vault.Owner, cursor string) (string, error) {
	if !validID(cursor) {
		return "", errors.New("invalid change cursor")
	}
	b, _, err := request(ctx, &owner.Access, owner.WriteToken, "GET", "/proposals/watch/"+cursor, nil, 64)
	if err != nil {
		return "", err
	}
	if !validID(string(b)) {
		return "", errors.New("invalid change cursor from relay")
	}
	return string(b), nil
}
