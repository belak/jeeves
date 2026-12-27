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
	kind := uint32(stat.Type)
	return kind == unix.MSDOS_SUPER_MAGIC || kind == unix.EXFAT_SUPER_MAGIC
}
