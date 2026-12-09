package library

import (
	"context"
	"errors"
	"os"
)

// SourceStamp contains only local stat results, never a trusted snapshot or a
// reason to authorize a deletion. Keep it in memory for the life of the watcher.
type SourceStamp struct {
	root  os.FileInfo
	items []sourceItem
}

func InspectSource(ctx context.Context, source string) (*SourceStamp, error) {
	info, err := os.Lstat(source)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("source must be a directory and may not be a symbolic link")
	}
	r, err := os.OpenRoot(source)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	items, err := inventory(ctx, r)
	if err != nil {
		return nil, err
	}
	return &SourceStamp{root: info, items: items}, nil
}

func (s *SourceStamp) Equal(other *SourceStamp) bool {
	return other != nil && sameFile(s.root, other.root) && equalInventory(s.items, other.items)
}

// ContainsDirectory also detects a bind-mounted alias of a directory in this tree.
func (s *SourceStamp) ContainsDirectory(info os.FileInfo) bool {
	if os.SameFile(s.root, info) {
		return true
	}
	for _, item := range s.items {
		if item.info.IsDir() && os.SameFile(item.info, info) {
			return true
		}
	}
	return false
}
