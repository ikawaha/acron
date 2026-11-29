//go:build windows

package config

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// grantUsers lets the Users group read path, as a directory under a shared
// folder would.
func grantUsers(t *testing.T, path string) {
	t.Helper()
	users, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_GROUP, TrusteeValue: windows.TrusteeValueFromSID(users)},
	}}, old)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

// others are the SIDs besides the allowed ones that path lets in.
func others(t *testing.T, path string) []string {
	t.Helper()
	allowed, err := allowedSIDs()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	return othersAllowed(dacl, allowed)
}

func TestSecureHomeWindows(t *testing.T) {
	home := t.TempDir()
	c := &Config{Home: home}
	// The temporary directory may let in others, or not: once checked, it
	// lets in only the user (and SYSTEM and Administrators), and a second
	// check changes nothing.
	if _, err := c.SecureHome(); err != nil {
		t.Fatal(err)
	}
	if got := others(t, home); len(got) != 0 {
		t.Fatalf("after the check, the directory lets in %v", got)
	}
	if fixed, err := c.SecureHome(); err != nil || len(fixed) != 0 {
		t.Fatalf("a private directory: fixed %v, %v", fixed, err)
	}

	// Users may read it, and the token in it.
	grantUsers(t, home)
	token := filepath.Join(home, "token")
	if err := os.WriteFile(token, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := others(t, token); len(got) == 0 {
		t.Fatal("the token does not inherit the access of Users")
	}
	fixed, err := c.SecureHome()
	if err != nil || len(fixed) != 1 {
		t.Fatalf("fixed %v, %v", fixed, err)
	}
	for _, p := range []string{home, token} {
		if got := others(t, p); len(got) != 0 {
			t.Errorf("%s still lets in %v", p, got)
		}
	}
	// The user still reads and writes in it.
	if b, err := os.ReadFile(token); err != nil || string(b) != "x" {
		t.Errorf("read the token: %q, %v", b, err)
	}
	if err := os.WriteFile(filepath.Join(home, "acron.db"), nil, 0o600); err != nil {
		t.Errorf("write in it: %v", err)
	}
	// Once fixed, nothing more to change.
	if fixed, err := c.SecureHome(); err != nil || len(fixed) != 0 {
		t.Errorf("again: fixed %v, %v", fixed, err)
	}
}
