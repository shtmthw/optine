package harnessSandbox

import (
	"fmt"

	"golang.org/x/sys/windows"
)

const (
	fileRead   = 0x1200a9 // list, read and run
	fileModify = 0x1301bf // also write and delete
	fileAdd    = 0x1201bf // write, but not delete
)

// lowLabel is the part of a security descriptor that lets programs of low
// integrity, which the sandbox's are, write. Without it only others can,
// whoever has been given access.
const lowLabel = "S:(ML;OICI;NW;;;LW)"

// labelLow lets the sandbox's programs write the folder path and everything
// that will be in it.
func labelLow(path string) error {
	sd, err := windows.SecurityDescriptorFromString(lowLabel)
	if err != nil {
		return err
	}
	sacl, _, err := sd.SACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, sacl); err != nil {
		return fmt.Errorf("labeling %s: %w", path, err)
	}

	return nil
}

// grant lets sid use path: access applies to path itself, inherited to
// everything in it. 0 grants nothing.
func grant(path string, sid *windows.SID, access, inherited windows.ACCESS_MASK) error {
	entry := func(mask windows.ACCESS_MASK, inheritance uint32) windows.EXPLICIT_ACCESS {
		return windows.EXPLICIT_ACCESS{
			AccessPermissions: mask,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       inheritance,
			Trustee:           trustee(sid),
		}
	}

	var entries []windows.EXPLICIT_ACCESS
	if access != 0 {
		entries = append(entries, entry(access, windows.NO_INHERITANCE))
	}
	if inherited != 0 {
		entries = append(entries, entry(inherited, windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT|windows.INHERIT_ONLY))
	}

	return editAccess(path, entries)
}

// revoke takes back everything sid was granted on path.
func revoke(path string, sid *windows.SID) error {
	return editAccess(path, []windows.EXPLICIT_ACCESS{{AccessMode: windows.REVOKE_ACCESS, Trustee: trustee(sid)}})
}

func trustee(sid *windows.SID) windows.TRUSTEE {
	return windows.TRUSTEE{
		TrusteeForm:  windows.TRUSTEE_IS_SID,
		TrusteeType:  windows.TRUSTEE_IS_USER,
		TrusteeValue: windows.TrusteeValueFromSID(sid),
	}
}

// editAccess changes who may use path, leaving everything else in place.
// Windows passes the change on to what is in it.
func editAccess(path string, entries []windows.EXPLICIT_ACCESS) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	dacl, err = windows.ACLFromEntries(entries, dacl)
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("changing the access to %s: %w", path, err)
	}

	return nil
}
