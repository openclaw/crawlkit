// Package testfs supplies temporary filesystem fixtures for tests.
package testfs

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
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

	// Go opens directories with backup semantics. Exercise the ACL on the
	// calling test goroutine even when its process holds backup privileges.
	runtime.LockOSThread()
	if err := windows.ImpersonateSelf(windows.SecurityImpersonation); err != nil {
		runtime.UnlockOSThread()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.RevertToSelf(); err != nil {
			t.Errorf("revert test thread token: %v", err)
			return // Leave the thread locked until the test goroutine exits.
		}
		runtime.UnlockOSThread()
	})
	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_ADJUST_PRIVILEGES, true, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	for _, name := range []string{"SeBackupPrivilege", "SeRestorePrivilege"} {
		privilege, err := windows.UTF16PtrFromString(name)
		if err != nil {
			t.Fatal(err)
		}
		privs := windows.Tokenprivileges{PrivilegeCount: 1}
		if err := windows.LookupPrivilegeValue(nil, privilege, &privs.Privileges[0].Luid); err != nil {
			t.Fatalf("look up %s: %v", name, err)
		}
		if err := windows.AdjustTokenPrivileges(token, false, &privs, 0, nil, nil); err != nil {
			t.Fatalf("disable %s: %v", name, err)
		}
	}
	if _, err := os.ReadDir(dir); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("directory listing error = %v, want permission denied", err)
	}
}
