// Package testfs supplies temporary filesystem fixtures for tests.
package testfs

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// DenyListing restricts the caller's temporary directory to named access.
// Children retain full access. Cleanup restores listing before TempDir removal.
func DenyListing(t *testing.T, dir string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	set := func(acl string) {
		t.Helper()
		sd, err := windows.SecurityDescriptorFromString("D:P" + acl + "(A;OICI;FA;;;" + sid + ")")
		if err != nil {
			t.Fatal(err)
		}
		dacl, _, err := sd.DACL()
		if err != nil {
			t.Fatal(err)
		}
		if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
			t.Fatal(err)
		}
	}
	set("(D;;0x1;;;" + sid + ")")
	t.Cleanup(func() { set("") })
	if _, err := os.ReadDir(dir); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("directory listing error = %v, want permission denied", err)
	}
}
