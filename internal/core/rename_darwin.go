package core

import "golang.org/x/sys/unix"

// renameExclusive renames unless something is at the new path.
func renameExclusive(from, to string) error {
	return unix.RenameatxNp(
		unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_EXCL)
}
