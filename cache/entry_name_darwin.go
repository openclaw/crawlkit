package cache

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/openclaw/crawlkit/internal/pathjoin"
	"golang.org/x/sys/unix"
)

// Darwin can report a directory entry's stored name without reading the
// parent directory. Ask about the link itself, including for dangling links.
func storedEntryName(path string) (string, bool) {
	// APFS can return the first-created name for every hard link to a
	// symlink. It cannot establish which of those entries was selected.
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

// APFS applies the volume's filename comparison to each sibling stage.
// Ask the filesystem which spelling reaches one private entry.
func stagedSQLiteNameMatch(stage, first, second string) (same, known bool, err error) {
	var fs unix.Statfs_t
	if stage == "" || unix.Statfs(stage, &fs) != nil || unix.ByteSliceToString(fs.Fstypename[:]) != "apfs" {
		return false, false, nil
	}
	// The previous directory is empty until publication starts.
	root, err := os.OpenRoot(pathjoin.Under(stage, "previous"))
	if err != nil {
		return false, false, err
	}
	defer root.Close()
	if err := root.Mkdir(first, 0o700); err != nil {
		return false, false, err
	}
	defer func() { err = errors.Join(err, root.Remove(first)) }()
	_, err = root.Lstat(second)
	if errors.Is(err, os.ErrNotExist) {
		return false, true, nil
	}
	return err == nil, true, err
}
