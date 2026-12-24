package domain

import (
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"slices"
	"strconv"
)

func validateOwnership(o *Ownership) error {
	if o == nil {
		return nil
	}
	if (o.UID == nil) != (o.GID == nil) {
		return ErrInvalid
	}
	if o.UID != nil && (*o.UID < 0 || *o.GID < 0 || uint64(*o.UID) >= 1<<32-1 || uint64(*o.GID) >= 1<<32-1) {
		return ErrInvalid
	}
	for _, v := range []struct {
		mode    string
		allowed uint64
	}{{o.Mode, 0777}, {o.DirMode, 02777}} {
		if v.mode != "" {
			n, e := strconv.ParseUint(v.mode, 8, 32)
			if e != nil || n & ^v.allowed != 0 {
				return ErrInvalid
			}
		}
	}
	return nil
}

func chmod(f *os.File, mode os.FileMode) error {
	if e := f.Chmod(mode); e != nil {
		return e
	}
	return verifyMode(f, mode)
}

var errVerification = fmt.Errorf("metadata verification failed: %w", os.ErrPermission)

func verifyMode(f *os.File, mode os.FileMode) error {
	st, e := f.Stat()
	if e != nil {
		return errVerification
	}
	// Linux can silently clear setgid when the caller lacks group membership.
	if UnixMode(st.Mode()) != UnixMode(mode) {
		return errVerification
	}
	return nil
}

func (r *Root) chown(f *os.File, uid, gid uint32) error {
	st, e := f.Stat()
	if e != nil {
		return e
	}
	_, _, oldUID, oldGID, _ := r.Files.Identity(st)
	if oldUID == uid && oldGID == gid {
		return nil
	}
	if fs, ok := r.Files.(interface {
		Chown(*os.File, int, int) error
	}); ok {
		e = fs.Chown(f, int(uid), int(gid))
	} else {
		e = f.Chown(int(uid), int(gid))
	}
	if e != nil {
		return e
	}
	st, e = f.Stat()
	if e != nil {
		return errVerification
	}
	_, _, actualUID, actualGID, _ := r.Files.Identity(st)
	if actualUID != uid || actualGID != gid {
		return errVerification
	}
	return nil
}

// Group membership is required to retain setgid on Linux. Check before
// changing public metadata, since the kernel can silently clear the bit.
func (r *Root) canSetGroup(gid uint32) bool {
	if id := r.execution; id != nil {
		return id.GID == gid || slices.Contains(id.Groups, gid)
	}
	groups, err := os.Getgroups()
	return os.Geteuid() == 0 || uint32(os.Getegid()) == gid || err == nil && slices.Contains(groups, int(gid))
}

func (r *Root) applyOwner(f *os.File, o *Ownership) error {
	if o == nil {
		return nil
	}
	st, e := f.Stat()
	if e != nil {
		return e
	}
	if st.IsDir() && o.Mode != "" || !st.IsDir() && o.DirMode != "" {
		return ErrInvalid
	}
	m := o.Mode
	if st.IsDir() {
		m = o.DirMode
	}
	_, _, uid, gid, _ := r.Files.Identity(st)
	change := o.UID != nil && (uid != uint32(*o.UID) || gid != uint32(*o.GID))
	if o.GID != nil {
		gid = uint32(*o.GID)
	}
	mode := st.Mode()
	if m != "" {
		bits, _ := strconv.ParseUint(m, 8, 32)
		mode = FileMode(uint32(bits))
	}
	if mode&os.ModeSetgid != 0 && !r.canSetGroup(gid) {
		return os.ErrPermission
	}
	if change {
		if e = r.chown(f, uint32(*o.UID), gid); e != nil {
			return e
		}
	}
	if m != "" || change && st.IsDir() {
		if e = r.chmod(f, mode); e != nil && change {
			return ErrUncertain
		}
		return e
	}
	return nil
}

func (r *Root) parentPermissions(p string) (os.FileInfo, ACL, error) {
	f, e := r.openMetadata(path.Dir(p))
	if e != nil {
		return nil, ACL{}, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return nil, ACL{}, e
	}
	if !st.IsDir() {
		return nil, ACL{}, ErrConflict
	}
	a, e := r.Files.GetACL(f, DefaultACL)
	return st, a, e
}

// preparePublication replaces staging metadata with destination metadata before
// rename. Renaming an inode does not trigger directory ACL or group inheritance.
func (r *Root) preparePublication(p string, f *os.File, exists bool, o *Ownership, explicitACL *ACL) error {
	staged, e := f.Stat()
	if e != nil {
		return e
	}
	// Keep the actual creating identity unless destination inheritance or an
	// explicit override applies. Remote filesystems can map process identities.
	_, _, uid, gid, _ := r.Files.Identity(staged)
	if r.execution != nil {
		uid, gid = r.execution.UID, r.execution.GID
	}
	mode := os.FileMode(0644)
	acl := ACLFromMode(mode)
	aclUnsupported := false
	if exists {
		old, e := r.openMetadata(p)
		if e != nil {
			return e
		}
		defer old.Close()
		st, e := old.Stat()
		if e != nil {
			return e
		}
		_, _, uid, gid, _ = r.Files.Identity(st)
		// Replacing contents retains execute permissions, but must not restore
		// setuid/setgid privilege bits that an ordinary Unix write would clear.
		mode = st.Mode() &^ (os.ModeSetuid | os.ModeSetgid)
		acl, e = r.Files.GetACL(old, AccessACL)
		if errors.Is(e, ErrACLUnsupported) {
			aclUnsupported = true
			acl = ACLFromMode(mode)
		} else if e != nil {
			return e
		}
	} else {
		parent, inherited, e := r.parentPermissions(p)
		if errors.Is(e, ErrACLUnsupported) {
			aclUnsupported = true
		} else if e != nil {
			return e
		}
		if parent.Mode()&os.ModeSetgid != 0 {
			_, _, _, gid, _ = r.Files.Identity(parent)
		}
		if len(inherited.Entries) != 0 {
			acl = inheritACL(inherited, 0666)
			mode = aclMode(acl)
		}
	}
	if explicitACL != nil {
		acl, e = NormalizeACL(*explicitACL)
		if e != nil {
			return e
		}
		mode = aclMode(acl)
		// An explicit ACL may never be silently discarded on a mode-only target.
		aclUnsupported = false
	}
	if o != nil && o.UID != nil {
		uid, gid = uint32(*o.UID), uint32(*o.GID)
	}
	if e := r.chown(f, uid, gid); e != nil {
		return e
	}
	// Install even a minimal ACL: otherwise named entries inherited from the
	// private staging directory could become effective after chmod.
	if e := r.Files.SetACL(f, AccessACL, acl); e != nil {
		// Permit mode-only filesystems, but never silently discard an ACL
		// obtained from an ACL-capable destination.
		if !aclUnsupported || !errors.Is(e, ErrACLUnsupported) {
			return e
		}
	}
	if o != nil && o.Mode != "" {
		n, _ := strconv.ParseUint(o.Mode, 8, 32)
		mode = FileMode(uint32(n))
	}
	if e := r.chmod(f, mode); e != nil {
		return e
	}
	if !aclUnsupported {
		got, e := r.Files.GetACL(f, AccessACL)
		if e != nil {
			return e
		}
		if !reflect.DeepEqual(got, aclWithMode(acl, mode)) {
			return os.ErrPermission
		}
	}
	return nil
}

func inheritACL(a ACL, mode os.FileMode) ACL {
	out := ACL{Entries: append([]ACLEntry(nil), a.Entries...)}
	hasMask := false
	for _, entry := range out.Entries {
		hasMask = hasMask || entry.Tag == ACLMask
	}
	for i := range out.Entries {
		entry := &out.Entries[i]
		bits := mode.Perm()
		switch entry.Tag {
		case ACLOwner:
			bits >>= 6
		case ACLMask:
			bits >>= 3
		case ACLOwningGroup:
			if hasMask {
				continue
			}
			bits >>= 3
		case ACLOther:
		default:
			continue
		}
		entry.Permissions = permissions(aclBits(entry.Permissions) & uint32(bits&7))
	}
	return out
}

func aclBits(p ACLPermissions) uint32 {
	var bits uint32
	for i, c := range p {
		if c != '-' {
			bits |= 1 << (2 - i)
		}
	}
	return bits
}

func permissions(bits uint32) ACLPermissions {
	p := []byte("---")
	for i, c := range []byte("rwx") {
		if bits&(1<<(2-i)) != 0 {
			p[i] = c
		}
	}
	return ACLPermissions(p)
}

func aclMode(a ACL) os.FileMode {
	var owner, group, mask, other uint32
	hasMask := false
	for _, entry := range a.Entries {
		switch entry.Tag {
		case ACLOwner:
			owner = aclBits(entry.Permissions)
		case ACLOwningGroup:
			group = aclBits(entry.Permissions)
		case ACLMask:
			mask, hasMask = aclBits(entry.Permissions), true
		case ACLOther:
			other = aclBits(entry.Permissions)
		}
	}
	if hasMask {
		group = mask
	}
	return os.FileMode(owner<<6 | group<<3 | other)
}

func (r *Root) SetOwnership(p string, o *Ownership) (Node, error) {
	p, e := r.mutable(p)
	if e != nil {
		return Node{}, e
	}
	if e = validateOwnership(o); e != nil {
		return Node{}, e
	}
	f, e := r.openMetadata(p)
	if e != nil {
		return Node{}, e
	}
	defer f.Close()
	if e = r.applyOwner(f, o); e != nil {
		if errors.Is(e, errVerification) {
			return Node{}, ErrUncertain
		}
		return Node{}, e
	}
	if e = f.Sync(); e != nil {
		return Node{}, ErrUncertain
	}
	n, e := r.describeFile(p, f)
	if e != nil {
		return Node{}, ErrUncertain
	}
	return n, nil
}
