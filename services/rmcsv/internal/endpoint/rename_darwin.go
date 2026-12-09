package endpoint

import "golang.org/x/sys/unix"

// RenameNewDirectory publishes a sibling directory without replacing an existing path.
func RenameNewDirectory(from, to string) error {
	return unix.RenamexNp(from, to, unix.RENAME_EXCL)
}
