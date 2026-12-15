package backup

import "golang.org/x/sys/unix"

const ancestorSearchFlag = unix.O_PATH

// Device numbers alone cannot distinguish a bind mount from its source.
func sameAttachmentMount(parent, child string) bool {
	var a, b unix.Statx_t
	return unix.Statx(unix.AT_FDCWD, parent, 0, unix.STATX_MNT_ID, &a) == nil &&
		unix.Statx(unix.AT_FDCWD, child, 0, unix.STATX_MNT_ID, &b) == nil &&
		a.Mask&b.Mask&unix.STATX_MNT_ID != 0 && a.Mnt_id == b.Mnt_id
}
