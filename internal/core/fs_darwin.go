package core

import "golang.org/x/sys/unix"

// onFAT says whether the filesystem that holds path is FAT or exFAT.
func onFAT(path string) bool {
	if pretendFAT(path) {
		return true
	}
	var stat unix.Statfs_t
	if unix.Statfs(path, &stat) != nil {
		return false
	}
	name := unix.ByteSliceToString(stat.Fstypename[:])
	return name == "msdos" || name == "exfat"
}
