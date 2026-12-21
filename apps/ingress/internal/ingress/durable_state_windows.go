//go:build windows

package ingress

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	winFileFlagOpenReparsePoint = 0x00200000
	winFileFlagBackupSemantics  = 0x02000000
	winFileFlagWriteThrough     = 0x80000000
	winLockfileFailImmediately  = 0x00000001
	winLockfileExclusiveLock    = 0x00000002
	winMoveFileReplaceExisting  = 0x00000001
	winMoveFileWriteThrough     = 0x00000008

	winFileReadAttributes                = 0x00000080
	winWriteDAC                          = 0x00040000
	winReadControl                       = 0x00020000
	winSEFileObject                      = 1
	winOwnerSecurityInformation          = 0x00000001
	winDACLSecurityInformation           = 0x00000004
	winProtectedDACLSecurityInformation  = 0x80000000
	winSDDLRevision1                     = 1
	winACLSizeInformationClass           = 2
	winSEDACLProtected                   = 0x1000
	winAceTypeAccessAllowed              = 0x00
	winAceTypeAccessDenied               = 0x01
	winAceTypeAccessAllowedObject        = 0x05
	winAceTypeAccessDeniedObject         = 0x06
	winAceTypeAccessDeniedCallback       = 0x0A
	winAceTypeAccessDeniedCallbackObject = 0x0C
	winInheritOnlyACE                    = 0x08
	winAceObjectTypePresent              = 0x00000001
	winAceInheritedObjectTypePresent     = 0x00000002

	winUnprotectedDACLSecurityInformation = 0x20000000

	winWellKnownSystemSID       = "S-1-5-18"
	winWellKnownAdminsSID       = "S-1-5-32-544"
	winWellKnownCreatorOwnerSID = "S-1-3-0"
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modKernel32.NewProc("LockFileEx")
	procUnlockFileEx = modKernel32.NewProc("UnlockFileEx")
	procMoveFileExW  = modKernel32.NewProc("MoveFileExW")

	modAdvapi32                                             = syscall.NewLazyDLL("advapi32.dll")
	procConvertStringSecurityDescriptorToSecurityDescriptorW = modAdvapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procGetSecurityDescriptorDacl                           = modAdvapi32.NewProc("GetSecurityDescriptorDacl")
	procGetSecurityDescriptorControl                        = modAdvapi32.NewProc("GetSecurityDescriptorControl")
	procSetSecurityInfo                                     = modAdvapi32.NewProc("SetSecurityInfo")
	procGetSecurityInfo                                     = modAdvapi32.NewProc("GetSecurityInfo")
	procGetAclInformation                                   = modAdvapi32.NewProc("GetAclInformation")
	procGetAce                                              = modAdvapi32.NewProc("GetAce")
	procEqualSid                                            = modAdvapi32.NewProc("EqualSid")
	procIsValidSid                                          = modAdvapi32.NewProc("IsValidSid")
)

type winACLSizeInformation struct {
	AceCount      uint32
	AclBytesInUse uint32
	AclBytesFree  uint32
}

type winACEHeader struct {
	AceType  byte
	AceFlags byte
	AceSize  uint16
}

type winWellKnownSIDSet struct {
	once         sync.Once
	system       *syscall.SID
	admins       *syscall.SID
	creatorOwner *syscall.SID
	err          error
}

var winWellKnownSIDs winWellKnownSIDSet

func loadWinWellKnownSIDs() (*syscall.SID, *syscall.SID, *syscall.SID, error) {
	winWellKnownSIDs.once.Do(func() {
		var err error
		if winWellKnownSIDs.system, err = syscall.StringToSid(winWellKnownSystemSID); err != nil {
			winWellKnownSIDs.err = fmt.Errorf("parse SYSTEM SID: %w", err)
			return
		}
		if winWellKnownSIDs.admins, err = syscall.StringToSid(winWellKnownAdminsSID); err != nil {
			winWellKnownSIDs.err = fmt.Errorf("parse Administrators SID: %w", err)
			return
		}
		if winWellKnownSIDs.creatorOwner, err = syscall.StringToSid(winWellKnownCreatorOwnerSID); err != nil {
			winWellKnownSIDs.err = fmt.Errorf("parse CREATOR OWNER SID: %w", err)
			return
		}
	})
	return winWellKnownSIDs.system, winWellKnownSIDs.admins, winWellKnownSIDs.creatorOwner, winWellKnownSIDs.err
}

func winCallErr(e1 error, op string) error {
	if e1 != nil && e1 != syscall.Errno(0) {
		return e1
	}
	return fmt.Errorf("%s failed", op)
}

func currentProcessUserSID() (*syscall.SID, string, error) {
	tok, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return nil, "", fmt.Errorf("open current process token: %w", err)
	}
	defer func() { _ = tok.Close() }()
	tokenUser, err := tok.GetTokenUser()
	if err != nil {
		return nil, "", fmt.Errorf("query current process token user: %w", err)
	}
	if tokenUser == nil || tokenUser.User.Sid == nil {
		return nil, "", errors.New("current process token user SID is empty")
	}
	sidCopy, err := tokenUser.User.Sid.Copy()
	if err != nil {
		return nil, "", fmt.Errorf("copy current process user SID: %w", err)
	}
	sidStr, err := sidCopy.String()
	if err != nil {
		return nil, "", fmt.Errorf("format current process user SID: %w", err)
	}
	return sidCopy, sidStr, nil
}

func winIsValidSid(sid unsafe.Pointer) bool {
	if sid == nil {
		return false
	}
	r1, _, _ := procIsValidSid.Call(uintptr(sid))
	return r1 != 0
}

func winSIDEqual(a unsafe.Pointer, b *syscall.SID) bool {
	if a == nil || b == nil {
		return false
	}
	r1, _, _ := procEqualSid.Call(uintptr(a), uintptr(unsafe.Pointer(b)))
	return r1 != 0
}

func winSIDToString(sid unsafe.Pointer) string {
	if !winIsValidSid(sid) {
		return "<invalid-sid>"
	}
	s, err := (*syscall.SID)(sid).String()
	if err != nil {
		return "<unknown-sid>"
	}
	return s
}

func validateWindowsLocalDurableDirPath(dir string) (string, error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" || trimmed == "." {
		return "", errors.New("durable state directory path is empty")
	}
	if strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, `//`) || strings.HasPrefix(trimmed, `\??`) {
		return "", fmt.Errorf("durable state directory %q must be a local drive path (UNC and Win32 device namespaces are not allowed)", dir)
	}
	if len(trimmed) >= 2 && trimmed[1] == ':' {
		c := trimmed[0]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			return "", fmt.Errorf("durable state directory %q has invalid drive prefix", dir)
		}
		if strings.ContainsRune(trimmed[2:], ':') {
			return "", fmt.Errorf("durable state directory %q must not contain alternate data streams", dir)
		}
	} else if strings.ContainsRune(trimmed, ':') {
		return "", fmt.Errorf("durable state directory %q must not contain ':' outside drive prefix", dir)
	}
	absTarget, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		return "", fmt.Errorf("resolve durable state directory %q: %w", dir, err)
	}
	target := filepath.Clean(absTarget)
	if strings.HasPrefix(target, `\\`) || strings.HasPrefix(target, `//`) || strings.HasPrefix(target, `\??`) {
		return "", fmt.Errorf("durable state directory %q must resolve to a local drive path", dir)
	}
	if len(target) < 3 || !((target[0] >= 'A' && target[0] <= 'Z') || (target[0] >= 'a' && target[0] <= 'z')) || target[1] != ':' || (target[2] != '\\' && target[2] != '/') {
		return "", fmt.Errorf("durable state directory %q must resolve to a local drive path", dir)
	}
	if strings.ContainsRune(target[2:], ':') {
		return "", fmt.Errorf("durable state directory %q must not contain alternate data streams", dir)
	}
	if filepath.Dir(target) == target {
		return "", fmt.Errorf("durable state directory %q must not be filesystem root", dir)
	}
	return target, nil
}

func verifyAncestorDirsNoSymlink(dir string) error {
	target, err := validateWindowsLocalDurableDirPath(dir)
	if err != nil {
		return err
	}
	for cur := target; ; {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		pathp, err := syscall.UTF16PtrFromString(cur)
		if err != nil {
			return &os.PathError{Op: "GetFileAttributes", Path: cur, Err: err}
		}
		attrs, err := syscall.GetFileAttributes(pathp)
		if err != nil {
			if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, syscall.ERROR_PATH_NOT_FOUND) {
				cur = parent
				continue
			}
			return fmt.Errorf("inspect durable state path component %q: %w", cur, &os.PathError{Op: "GetFileAttributes", Path: cur, Err: err})
		}
		if attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			if cur == target {
				return fmt.Errorf("durable state directory %q must not be a symlink or reparse point", dir)
			}
			return fmt.Errorf("durable state directory %q has symlink or reparse-point ancestor %q", dir, cur)
		}
		if cur != target && attrs&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return fmt.Errorf("durable state directory %q has non-directory ancestor %q", dir, cur)
		}
		cur = parent
	}
	return nil
}

func parseSDDLSecurityDescriptor(dir, sddl string) (unsafe.Pointer, error) {
	sddlPtr, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		return nil, fmt.Errorf("encode SDDL for %q: %w", dir, err)
	}
	var sd unsafe.Pointer
	r1, _, e1 := procConvertStringSecurityDescriptorToSecurityDescriptorW.Call(
		uintptr(unsafe.Pointer(sddlPtr)),
		winSDDLRevision1,
		uintptr(unsafe.Pointer(&sd)),
		0,
	)
	if r1 == 0 || sd == nil {
		return nil, fmt.Errorf("parse DACL SDDL for %q: %w", dir, winCallErr(e1, "ConvertStringSecurityDescriptorToSecurityDescriptorW"))
	}
	return sd, nil
}

func privateDirSDDLForCurrentUser(dir string) (string, error) {
	_, userSIDStr, err := currentProcessUserSID()
	if err != nil {
		return "", fmt.Errorf("resolve current user SID for %q: %w", dir, err)
	}
	if strings.EqualFold(userSIDStr, winWellKnownSystemSID) {
		return "D:P(A;OICI;FA;;;SY)", nil
	}
	return fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)", userSIDStr), nil
}

func createPrivateDirNoFollow(dir string) error {
	target, err := validateWindowsLocalDurableDirPath(dir)
	if err != nil {
		return err
	}

	var ancestors []string
	for cur := filepath.Dir(target); filepath.Dir(cur) != cur; cur = filepath.Dir(cur) {
		ancestors = append(ancestors, cur)
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		part := ancestors[i]
		partPtr, err := syscall.UTF16PtrFromString(part)
		if err != nil {
			return &os.PathError{Op: "GetFileAttributes", Path: part, Err: err}
		}
		attrs, err := syscall.GetFileAttributes(partPtr)
		if err != nil {
			if !errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) && !errors.Is(err, syscall.ERROR_PATH_NOT_FOUND) {
				return fmt.Errorf("inspect durable state path component %q: %w", part, &os.PathError{Op: "GetFileAttributes", Path: part, Err: err})
			}
			mkErr := os.Mkdir(part, 0o700)
			if mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return fmt.Errorf("create durable state ancestor directory %q: %w", part, mkErr)
			}
			attrs, err = syscall.GetFileAttributes(partPtr)
			if err != nil {
				return fmt.Errorf("inspect durable state path component %q: %w", part, &os.PathError{Op: "GetFileAttributes", Path: part, Err: err})
			}
		}
		if attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("durable state directory %q has symlink or reparse-point ancestor %q", dir, part)
		}
		if attrs&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return fmt.Errorf("durable state directory %q has non-directory ancestor %q", dir, part)
		}
	}

	sddl, err := privateDirSDDLForCurrentUser(dir)
	if err != nil {
		return err
	}
	sd, err := parseSDDLSecurityDescriptor(dir, sddl)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = syscall.LocalFree(syscall.Handle(uintptr(sd)))
	}()

	pathp, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return &os.PathError{Op: "CreateDirectory", Path: dir, Err: err}
	}
	var sa syscall.SecurityAttributes
	sa.Length = uint32(unsafe.Sizeof(sa))
	sa.SecurityDescriptor = uintptr(sd)
	if err := syscall.CreateDirectory(pathp, &sa); err != nil {
		return fmt.Errorf("create durable state directory %q: %w", dir, &os.PathError{Op: "CreateDirectory", Path: target, Err: err})
	}
	return nil
}

func applyProtectedSDDLToDir(dir, sddl string) error {
	return applySDDLToDir(dir, sddl, true)
}

func applySDDLToDir(dir, sddl string, protected bool) error {
	if err := verifyAncestorDirsNoSymlink(dir); err != nil {
		return err
	}
	sd, err := parseSDDLSecurityDescriptor(dir, sddl)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = syscall.LocalFree(syscall.Handle(uintptr(sd)))
	}()

	var daclPresent uint32
	var dacl unsafe.Pointer
	var daclDefaulted uint32
	r1, _, e1 := procGetSecurityDescriptorDacl.Call(
		uintptr(sd),
		uintptr(unsafe.Pointer(&daclPresent)),
		uintptr(unsafe.Pointer(&dacl)),
		uintptr(unsafe.Pointer(&daclDefaulted)),
	)
	if r1 == 0 || daclPresent == 0 || dacl == nil {
		return fmt.Errorf("extract DACL for %q: %w", dir, winCallErr(e1, "GetSecurityDescriptorDacl"))
	}

	pathp, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return &os.PathError{Op: "CreateFile", Path: dir, Err: err}
	}
	h, err := syscall.CreateFile(
		pathp,
		winWriteDAC|winReadControl|winFileReadAttributes,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		winFileFlagBackupSemantics|winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		return &os.PathError{Op: "CreateFile", Path: dir, Err: err}
	}
	var bhfi syscall.ByHandleFileInformation
	if infoErr := syscall.GetFileInformationByHandle(h, &bhfi); infoErr != nil {
		_ = syscall.CloseHandle(h)
		return &os.PathError{Op: "GetFileInformationByHandle", Path: dir, Err: infoErr}
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = syscall.CloseHandle(h)
		return fmt.Errorf("durable state directory %q must not be a symlink or reparse point", dir)
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		_ = syscall.CloseHandle(h)
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}

	secInfo := uintptr(winDACLSecurityInformation)
	if protected {
		secInfo |= winProtectedDACLSecurityInformation
	} else {
		secInfo |= winUnprotectedDACLSecurityInformation
	}
	r1, _, _ = procSetSecurityInfo.Call(
		uintptr(h),
		winSEFileObject,
		secInfo,
		0,
		0,
		uintptr(dacl),
		0,
	)
	closeErr := syscall.CloseHandle(h)
	if r1 != 0 {
		return fmt.Errorf("apply DACL to durable state directory %q: %w", dir, syscall.Errno(r1))
	}
	if closeErr != nil {
		return &os.PathError{Op: "CloseHandle", Path: dir, Err: closeErr}
	}
	return nil
}

func isAllowedWinTrusteeSID(sid unsafe.Pointer, aceFlags byte, currentUser, systemSID, adminsSID, creatorOwnerSID *syscall.SID) bool {
	if winSIDEqual(sid, currentUser) ||
		winSIDEqual(sid, systemSID) ||
		winSIDEqual(sid, adminsSID) {
		return true
	}
	if aceFlags&winInheritOnlyACE != 0 && winSIDEqual(sid, creatorOwnerSID) {
		return true
	}
	return false
}

// verifyWinDirHandleSecurity enforces the existing-directory security contract:
// it strictly verifies that the directory owner is currentUserSID, SYSTEM, or
// Administrators, that a non-NULL DACL is present, and that every ACCESS_ALLOWED
// trustee SID is limited to currentUserSID, SYSTEM, Administrators, or
// inherit-only CREATOR OWNER. Existing directories (such as %TEMP%-inherited
// paths) are permitted without requiring SE_DACL_PROTECTED so long as all
// effective trustees satisfy this allowlist, whereas newly created directories
// (createPrivateDirNoFollow) and launcher-provisioned directories enforce
// SE_DACL_PROTECTED (D:P).
func verifyWinDirHandleSecurity(h syscall.Handle, dir string) error {
	currentUserSID, _, err := currentProcessUserSID()
	if err != nil {
		return fmt.Errorf("resolve current user SID for durable state directory %q: %w", dir, err)
	}
	systemSID, adminsSID, creatorOwnerSID, err := loadWinWellKnownSIDs()
	if err != nil {
		return fmt.Errorf("resolve well-known SIDs for durable state directory %q: %w", dir, err)
	}

	var ownerSID unsafe.Pointer
	var dacl unsafe.Pointer
	var sd unsafe.Pointer
	r1, _, _ := procGetSecurityInfo.Call(
		uintptr(h),
		winSEFileObject,
		winOwnerSecurityInformation|winDACLSecurityInformation,
		uintptr(unsafe.Pointer(&ownerSID)),
		0,
		uintptr(unsafe.Pointer(&dacl)),
		0,
		uintptr(unsafe.Pointer(&sd)),
	)
	if r1 != 0 {
		return &os.PathError{Op: "GetSecurityInfo", Path: dir, Err: syscall.Errno(r1)}
	}
	if sd == nil {
		return fmt.Errorf("inspect durable state directory %q: GetSecurityInfo returned nil security descriptor", dir)
	}
	defer func() {
		_, _ = syscall.LocalFree(syscall.Handle(uintptr(sd)))
	}()

	if !winIsValidSid(ownerSID) {
		return fmt.Errorf("durable state directory %q has missing or invalid owner SID", dir)
	}
	if !winSIDEqual(ownerSID, currentUserSID) &&
		!winSIDEqual(ownerSID, systemSID) &&
		!winSIDEqual(ownerSID, adminsSID) {
		return fmt.Errorf("durable state directory %q is owned by disallowed SID %s", dir, winSIDToString(ownerSID))
	}

	if dacl == nil {
		return fmt.Errorf("durable state directory %q has a NULL DACL granting unrestricted access", dir)
	}
	var aclSizeInfo winACLSizeInformation
	r1, _, e1 := procGetAclInformation.Call(
		uintptr(dacl),
		uintptr(unsafe.Pointer(&aclSizeInfo)),
		unsafe.Sizeof(aclSizeInfo),
		winACLSizeInformationClass,
	)
	if r1 == 0 {
		return fmt.Errorf("inspect DACL of durable state directory %q: %w", dir, winCallErr(e1, "GetAclInformation"))
	}
	for i := uint32(0); i < aclSizeInfo.AceCount; i++ {
		var acePtr unsafe.Pointer
		r1, _, e1 := procGetAce.Call(
			uintptr(dacl),
			uintptr(i),
			uintptr(unsafe.Pointer(&acePtr)),
		)
		if r1 == 0 || acePtr == nil {
			return fmt.Errorf("read ACE %d of durable state directory %q: %w", i, dir, winCallErr(e1, "GetAce"))
		}
		hdr := (*winACEHeader)(acePtr)
		if hdr.AceSize < 4 {
			return fmt.Errorf("durable state directory %q DACL contains malformed ACE %d (size %d)", dir, i, hdr.AceSize)
		}
		aceBytes := unsafe.Slice((*byte)(acePtr), int(hdr.AceSize))
		var sidOffset int
		switch hdr.AceType {
		case winAceTypeAccessDenied,
			winAceTypeAccessDeniedObject,
			winAceTypeAccessDeniedCallback,
			winAceTypeAccessDeniedCallbackObject:
			continue
		case winAceTypeAccessAllowed:
			sidOffset = 8
		case winAceTypeAccessAllowedObject:
			if len(aceBytes) < 12 {
				return fmt.Errorf("durable state directory %q DACL contains truncated object ACE %d (%d bytes)", dir, i, len(aceBytes))
			}
			flags := binary.LittleEndian.Uint32(aceBytes[8:12])
			if flags&^(winAceObjectTypePresent|winAceInheritedObjectTypePresent) != 0 {
				return fmt.Errorf("durable state directory %q DACL contains object ACE %d with unsupported flags 0x%x", dir, i, flags)
			}
			sidOffset = 12
			if flags&winAceObjectTypePresent != 0 {
				sidOffset += 16
			}
			if flags&winAceInheritedObjectTypePresent != 0 {
				sidOffset += 16
			}
		default:
			return fmt.Errorf("durable state directory %q DACL contains unsupported ACE type 0x%02x", dir, hdr.AceType)
		}
		if sidOffset+8 > len(aceBytes) {
			return fmt.Errorf("durable state directory %q DACL contains truncated SID in ACE %d", dir, i)
		}
		sidPtr := unsafe.Add(acePtr, sidOffset)
		if !winIsValidSid(sidPtr) {
			return fmt.Errorf("durable state directory %q DACL contains invalid trustee SID in ACE %d", dir, i)
		}
		sidLen := int(syscall.GetLengthSid((*syscall.SID)(sidPtr)))
		if sidLen < 8 || sidOffset+sidLen > len(aceBytes) {
			return fmt.Errorf("durable state directory %q DACL contains out-of-bounds trustee SID in ACE %d", dir, i)
		}
		if !isAllowedWinTrusteeSID(sidPtr, hdr.AceFlags, currentUserSID, systemSID, adminsSID, creatorOwnerSID) {
			return fmt.Errorf("durable state directory %q DACL grants access to disallowed trustee %s", dir, winSIDToString(sidPtr))
		}
	}
	return nil
}

func verifyDirNoFollowIdentity(dir string) (durableDirIdentity, error) {
	if err := verifyAncestorDirsNoSymlink(dir); err != nil {
		return durableDirIdentity{}, err
	}
	pathp, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return durableDirIdentity{}, &os.PathError{Op: "lstat", Path: dir, Err: err}
	}
	attrs, err := syscall.GetFileAttributes(pathp)
	if err != nil {
		return durableDirIdentity{}, &os.PathError{Op: "GetFileAttributes", Path: dir, Err: err}
	}
	if attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return durableDirIdentity{}, fmt.Errorf("durable state directory %q must not be a symlink or reparse point", dir)
	}
	if attrs&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return durableDirIdentity{}, fmt.Errorf("durable state path %q is not a directory", dir)
	}

	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_READ|winReadControl,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		winFileFlagBackupSemantics|winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		return durableDirIdentity{}, &os.PathError{Op: "CreateFile", Path: dir, Err: err}
	}
	var bhfi syscall.ByHandleFileInformation
	if infoErr := syscall.GetFileInformationByHandle(h, &bhfi); infoErr != nil {
		_ = syscall.CloseHandle(h)
		return durableDirIdentity{}, &os.PathError{Op: "GetFileInformationByHandle", Path: dir, Err: infoErr}
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = syscall.CloseHandle(h)
		return durableDirIdentity{}, fmt.Errorf("durable state directory %q must not be a symlink or reparse point", dir)
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		_ = syscall.CloseHandle(h)
		return durableDirIdentity{}, fmt.Errorf("durable state path %q is not a directory", dir)
	}
	aclErr := verifyWinDirHandleSecurity(h, dir)
	closeErr := syscall.CloseHandle(h)
	if aclErr != nil {
		return durableDirIdentity{}, aclErr
	}
	if closeErr != nil {
		return durableDirIdentity{}, &os.PathError{Op: "CloseHandle", Path: dir, Err: closeErr}
	}
	return durableDirIdentity{
		valid:         true,
		volSerial:     bhfi.VolumeSerialNumber,
		fileIndexHigh: bhfi.FileIndexHigh,
		fileIndexLow:  bhfi.FileIndexLow,
	}, nil
}

func verifyDirNoFollow(dir string) error {
	_, err := verifyDirNoFollowIdentity(dir)
	return err
}

func verifyRegularFileNotSymlink(path string) error {
	pathp, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	attrs, err := syscall.GetFileAttributes(pathp)
	if err != nil {
		pathErr := &os.PathError{Op: "GetFileAttributes", Path: path, Err: err}
		if errors.Is(pathErr, os.ErrNotExist) {
			return nil
		}
		return pathErr
	}
	if attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("durable state file %q must not be a symlink or reparse point", path)
	}
	if attrs&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("durable state file %q is not a regular file", path)
	}
	return nil
}

func verifyWinRegularHandle(h syscall.Handle, path string) error {
	fileType, err := syscall.GetFileType(h)
	if err != nil {
		return &os.PathError{Op: "GetFileType", Path: path, Err: err}
	}
	if fileType != syscall.FILE_TYPE_DISK {
		return fmt.Errorf("durable state file %q is not a regular disk file", path)
	}
	var bhfi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &bhfi); err != nil {
		return &os.PathError{Op: "GetFileInformationByHandle", Path: path, Err: err}
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("durable state file %q must not be a symlink or reparse point", path)
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("durable state file %q is not a regular file", path)
	}
	return nil
}

func openFileNoFollowRead(path string) (*os.File, error) {
	pathp, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := verifyWinRegularHandle(h, path); err != nil {
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// openTempFileNoFollow creates a unique temporary file without following
// symlinks or reparse points, opening it with FILE_FLAG_WRITE_THROUGH so
// writes bypass lazy OS cache deferrals. Combined with FlushFileBuffers
// (tmpFile.Sync()) and same-volume MoveFileExW(MOVEFILE_REPLACE_EXISTING |
// MOVEFILE_WRITE_THROUGH), committed quota state survives abrupt process
// termination (TerminateProcess / crash). Note that Windows provides no
// universal POSIX-equivalent directory fsync across all filesystems and
// storage controllers, so power-loss durability beyond NTFS write-through
// relies on the two-file pendingEpochReset / fail-closed startup recovery.
func openTempFileNoFollow(path string) (*os.File, error) {
	pathp, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.CREATE_NEW,
		syscall.FILE_ATTRIBUTE_NORMAL|winFileFlagOpenReparsePoint|winFileFlagWriteThrough,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := verifyWinRegularHandle(h, path); err != nil {
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// renameFileAtomic atomically replaces destPath with tmpPath on the same
// volume using Win32 MoveFileExW with MOVEFILE_REPLACE_EXISTING and
// MOVEFILE_WRITE_THROUGH. Process-crash durability is preserved once the
// write-through temp file is synced and renamed; on power loss, Windows
// metadata flush semantics depend on the underlying NTFS/volume driver.
func renameFileAtomic(tmpPath, destPath string) error {
	fromPtr, err := syscall.UTF16PtrFromString(tmpPath)
	if err != nil {
		return &os.PathError{Op: "MoveFileExW", Path: tmpPath, Err: err}
	}
	toPtr, err := syscall.UTF16PtrFromString(destPath)
	if err != nil {
		return &os.PathError{Op: "MoveFileExW", Path: destPath, Err: err}
	}
	r1, _, e1 := procMoveFileExW.Call(
		uintptr(unsafe.Pointer(fromPtr)),
		uintptr(unsafe.Pointer(toPtr)),
		uintptr(winMoveFileReplaceExisting|winMoveFileWriteThrough),
	)
	if r1 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			return &os.PathError{Op: "MoveFileExW", Path: destPath, Err: e1}
		}
		return &os.PathError{Op: "MoveFileExW", Path: destPath, Err: errors.New("MoveFileExW failed")}
	}
	return nil
}

// isWindowsDirSyncFallbackErr reports Windows filesystem/ACL errors indicating
// that directory-handle opening or FlushFileBuffers is not permitted or not
// supported by the volume (e.g. restricted directory ACLs, FAT32/exFAT/SMB).
func isWindowsDirSyncFallbackErr(err error) bool {
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) ||
		errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.Errno(1)) || // ERROR_INVALID_FUNCTION
		errors.Is(err, syscall.Errno(50)) || // ERROR_NOT_SUPPORTED
		errors.Is(err, errors.ErrUnsupported)
}

// syncDirectoryNoFollow validates that dir is a real non-reparse directory and
// flushes the directory handle with FlushFileBuffers when permitted by the
// volume/ACL. If Windows returns ERROR_ACCESS_DENIED, ERROR_INVALID_FUNCTION,
// or ERROR_NOT_SUPPORTED for directory-handle opening or flushing (e.g.,
// restricted directory ACLs or non-NTFS volumes), it falls back cleanly after
// verifyDirNoFollow because temp-file FILE_FLAG_WRITE_THROUGH + FlushFileBuffers
// + MoveFileExW(MOVEFILE_WRITE_THROUGH) already provide the process-crash
// durability boundary on Windows.
func syncDirectoryNoFollow(dir string) error {
	if err := verifyDirNoFollow(dir); err != nil {
		return err
	}
	pathp, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return &os.PathError{Op: "CreateFile", Path: dir, Err: err}
	}
	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		winFileFlagBackupSemantics|winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		if isWindowsDirSyncFallbackErr(err) {
			return nil
		}
		return &os.PathError{Op: "CreateFile", Path: dir, Err: err}
	}
	var bhfi syscall.ByHandleFileInformation
	if infoErr := syscall.GetFileInformationByHandle(h, &bhfi); infoErr != nil {
		_ = syscall.CloseHandle(h)
		return &os.PathError{Op: "GetFileInformationByHandle", Path: dir, Err: infoErr}
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = syscall.CloseHandle(h)
		return fmt.Errorf("durable state directory %q must not be a symlink or reparse point", dir)
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		_ = syscall.CloseHandle(h)
		return fmt.Errorf("durable state path %q is not a directory", dir)
	}
	flushErr := syscall.FlushFileBuffers(h)
	closeErr := syscall.CloseHandle(h)
	if flushErr != nil && !isWindowsDirSyncFallbackErr(flushErr) {
		return errors.Join(&os.PathError{Op: "FlushFileBuffers", Path: dir, Err: flushErr}, closeErr)
	}
	if closeErr != nil {
		return &os.PathError{Op: "CloseHandle", Path: dir, Err: closeErr}
	}
	return nil
}
func acquireExclusiveLockNoFollow(lockPath string) (*os.File, error) {
	if err := verifyRegularFileNotSymlink(lockPath); err != nil {
		return nil, err
	}
	pathp, err := syscall.UTF16PtrFromString(lockPath)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: lockPath, Err: err}
	}
	h, err := syscall.CreateFile(
		pathp,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL|winFileFlagOpenReparsePoint,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("open durable state lock %q: %w", lockPath, &os.PathError{Op: "open", Path: lockPath, Err: err})
	}
	if err := verifyWinRegularHandle(h, lockPath); err != nil {
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	var ol syscall.Overlapped
	r1, _, e1 := procLockFileEx.Call(
		uintptr(h),
		uintptr(winLockfileExclusiveLock|winLockfileFailImmediately),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		_ = syscall.CloseHandle(h)
		if e1 != nil && e1 != syscall.Errno(0) {
			return nil, fmt.Errorf("acquire exclusive lock on %q: %w", lockPath, e1)
		}
		return nil, fmt.Errorf("acquire exclusive lock on %q: LockFileEx failed", lockPath)
	}
	return os.NewFile(uintptr(h), lockPath), nil
}

func releaseExclusiveLock(f *os.File) error {
	if f == nil {
		return nil
	}
	var ol syscall.Overlapped
	var unlockErr error
	r1, _, e1 := procUnlockFileEx.Call(
		f.Fd(),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			unlockErr = e1
		} else {
			unlockErr = errors.New("UnlockFileEx failed")
		}
	}
	closeErr := f.Close()
	return errors.Join(unlockErr, closeErr)
}
