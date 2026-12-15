package backup

import (
	"testing"

	"github.com/openclaw/crawlkit/internal/testfs"
)

func TestRestoreWithWindowsDirectoryListingDenied(t *testing.T) {
	root := t.TempDir()
	testfs.DenyListing(t, root)
	checkRestoreWithoutListing(t, root)
}
