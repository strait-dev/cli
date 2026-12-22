//go:build windows

package credentials

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// readMask is every access right that lets a holder read the file's contents.
const readMask = windows.FILE_READ_DATA | windows.GENERIC_READ | windows.GENERIC_ALL

// trustedSIDs may read the file besides its owner: the system and the local administrators, who can take
// any file on the machine anyway.
var trustedSIDs = []string{"S-1-5-18", "S-1-5-32-544"}

// readersBesidesOwner lists the SIDs that the file's access list lets read it, other than its owner, the
// current user and trustedSIDs. A file with no access list at all lets everyone in.
func readersBesidesOwner(t *testing.T, path string) []string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("read the security of %s: %v", path, err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatalf("read the owner of %s: %v", path, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatalf("read the access list of %s: %v", path, err)
	}
	if dacl == nil {
		return []string{"everyone (no access list)"}
	}
	allowed := map[string]bool{owner.String(): true}
	if user, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil {
		allowed[user.User.Sid.String()] = true
	}
	for _, sid := range trustedSIDs {
		allowed[sid] = true
	}
	var readers []string
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatalf("read entry %d of the access list of %s: %v", i, path, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Mask&readMask == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		if !allowed[sid] {
			readers = append(readers, sid)
		}
	}
	return readers
}

// userConfigFolder is a fresh folder under the user's config folder, where the CLI keeps the file by
// default, so it inherits the access list a real install gets.
func userConfigFolder(t *testing.T) string {
	t.Helper()
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("find the user config folder: %v", err)
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	dir := filepath.Join(base, "strait-acl-test-"+hex.EncodeToString(suffix))
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// tempFolder is a folder under the user's temporary folder, a place a person may point the CLI at.
func tempFolder(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// TestCredentialsFileIsOwnerOnlyOnWindows checks what file modes cannot on Windows: that the saved login
// file and its folder are readable only by their owner (and the system and administrators). It runs in the
// Windows job of .github/workflows/windows-credentials.yml.
func TestCredentialsFileIsOwnerOnlyOnWindows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		dir  func(*testing.T) string
	}{
		{"the user config folder", userConfigFolder},
		{"a temporary folder", tempFolder},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFileStore(tt.dir(t))
			if err := f.set("default", "strait_windowsacltestkey0123456789"); err != nil {
				t.Fatalf("save a key: %v", err)
			}
			for _, path := range []string{f.path, filepath.Dir(f.path)} {
				if readers := readersBesidesOwner(t, path); len(readers) > 0 {
					t.Errorf("%s can be read by %s", path, strings.Join(readers, ", "))
				}
			}
		})
	}
}

// TestReadersBesidesOwnerSeesEveryone proves the check above can fail: a file that grants Everyone read
// is reported.
func TestReadersBesidesOwnerSeesEveryone(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "open")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatalf("open the file to everyone: %v", err)
	}
	if readers := readersBesidesOwner(t, path); len(readers) != 1 || readers[0] != "S-1-1-0" {
		t.Fatalf("readers = %v, want [S-1-1-0] (Everyone)", readers)
	}
}
