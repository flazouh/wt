package gitwt

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// log2phys is struct log2phys from <sys/fcntl.h>, which packs it to 4 bytes.
type log2phys struct {
	flags            uint32
	contigLo, contHi uint32
	devLo, devHi     uint32
}

func physical(file *os.File) (int64, error) {
	var l log2phys
	if _, _, errno := unix.Syscall(unix.SYS_FCNTL, file.Fd(), 49, uintptr(unsafe.Pointer(&l))); errno != 0 {
		return 0, errno
	}
	return int64(l.devHi)<<32 | int64(l.devLo), nil
}
