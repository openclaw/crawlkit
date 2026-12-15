package backup

import "golang.org/x/sys/unix"

const ancestorSearchFlag = unix.O_SEARCH

func sameAttachmentMount(parent, child string) bool {
	var a, b unix.Statfs_t
	return unix.Statfs(parent, &a) == nil && unix.Statfs(child, &b) == nil && a.Fsid == b.Fsid
}
