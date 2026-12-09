package endpoint

import "golang.org/x/sys/unix"

// RenameNewDirectory publishes a sibling directory without replacing an existing path.
func RenameNewDirectory(from, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
}
