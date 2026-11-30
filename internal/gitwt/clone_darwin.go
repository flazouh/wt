package gitwt

import (
	"io/fs"
	"syscall"

	"golang.org/x/sys/unix"
)

func clone(src, dst string) error {
	return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
}

// cloneable refuses a file with flags: a clone would carry them, and an
// immutable one could never be rewritten.
func cloneable(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Flags == 0
}
