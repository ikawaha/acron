//go:build windows

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SecureHome makes sure that only the user, SYSTEM and Administrators can
// use the data directory, as 0700 does on Unix: it refuses a directory that
// another user owns, and when its access control list lets others in
// (Users, Everyone, ...), gives it one of its own that allows only these,
// which the files in it (the token, the database, the socket, the logs)
// inherit. It returns what it changed.
func (c *Config) SecureHome() ([]string, error) {
	if _, err := os.Stat(c.Home); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	allowed, err := allowedSIDs()
	if err != nil {
		return nil, err
	}
	sd, err := windows.GetNamedSecurityInfo(c.Home, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, fmt.Errorf("read the access of %s: %w", c.Home, err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return nil, err
	}
	if !sidIn(owner, allowed) {
		return nil, fmt.Errorf("%s is owned by another user (%s); acron keeps its data and token where only this user can read them", c.Home, owner)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	if others := othersAllowed(dacl, allowed); len(others) == 0 {
		return nil, nil
	} else if err := restrictHome(c.Home, allowed); err != nil {
		return nil, fmt.Errorf("restrict the access of %s: %w", c.Home, err)
	} else {
		return []string{fmt.Sprintf("%s: took away the access of %v; only this user, SYSTEM and Administrators can use it", c.Home, others)}, nil
	}
}

// allowedSIDs are those that may use the data directory: this user,
// SYSTEM, Administrators, and CREATOR OWNER (which an inherited list has
// for the owner of what is created in it).
func allowedSIDs() ([]*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sids := []*windows.SID{u.User.Sid}
	for _, w := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid, windows.WinCreatorOwnerSid} {
		s, err := windows.CreateWellKnownSid(w)
		if err != nil {
			return nil, err
		}
		sids = append(sids, s)
	}
	return sids, nil
}

func sidIn(s *windows.SID, list []*windows.SID) bool {
	for _, a := range list {
		if s.Equals(a) {
			return true
		}
	}
	return false
}

// othersAllowed are the SIDs that the access allowed entries of dacl let in
// besides allowed; a nil list (no DACL) lets everyone in.
func othersAllowed(dacl *windows.ACL, allowed []*windows.SID) []string {
	if dacl == nil {
		return []string{"Everyone (no access control list)"}
	}
	var others []string
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue // a denial takes nothing away from the user
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sidIn(sid, allowed) {
			others = append(others, sid.String())
		}
	}
	return others
}

// restrictHome gives the directory a protected list that allows full
// control to this user, SYSTEM and Administrators, inherited by all in it.
func restrictHome(path string, allowed []*windows.SID) error {
	var entries []windows.EXPLICIT_ACCESS
	for _, s := range allowed[:3] { // CREATOR OWNER is not needed: the user owns what it creates
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.SET_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(s),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
