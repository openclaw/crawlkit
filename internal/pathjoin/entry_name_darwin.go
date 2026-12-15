package pathjoin

import (
	"encoding/binary"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// StoredEntryName queries the filesystem for the spelling of a leaf.
// Darwin can report a directory entry's stored name without reading the
// parent directory. Ask about the link itself, including for dangling links.
func StoredEntryName(path string) (string, bool) {
	// APFS can return the first link's name for every hard link to a symlink.
	var info unix.Stat_t
	if err := unix.Lstat(path, &info); err != nil || info.Mode&unix.S_IFMT == unix.S_IFLNK && info.Nlink > 1 {
		return "", false
	}
	p, err := unix.BytePtrFromString(path)
	if err != nil {
		return "", false
	}
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_NAME}
	// The kernel writes a uint32 length and an attrreference_t (offset
	// relative to the reference, length including NUL) followed by the name.
	var data [12 + unix.PathMax]byte
	_, _, errno := unix.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data)), unix.FSOPT_NOFOLLOW, 0)
	if errno != 0 {
		return "", false
	}
	total := int(binary.NativeEndian.Uint32(data[:4]))
	start := 4 + int(int32(binary.NativeEndian.Uint32(data[4:8])))
	size := int(binary.NativeEndian.Uint32(data[8:12]))
	if total > len(data) || start < 12 || size < 2 || start+size > total || data[start+size-1] != 0 {
		return "", false
	}
	name := string(data[start : start+size-1])
	return name, name != "." && name != ".." && filepath.Base(name) == name && !strings.ContainsRune(name, 0)
}
