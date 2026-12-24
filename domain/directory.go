package domain

import (
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"strconv"
	"syscall"
)

var ErrDirectoryPublish = fmt.Errorf("directory publication requires write access to the prepared directory and its parent: %w", os.ErrPermission)
var ErrCrossDevice = errors.New("root staging and target must be on the same filesystem")

type DirectoryACLs struct {
	Access  *ACL `json:"access,omitempty"`
	Default *ACL `json:"default,omitempty"`
}

type DirectoryOptions struct {
	Ownership *Ownership     `json:"ownership,omitempty"`
	ACL       *DirectoryACLs `json:"acl,omitempty"`
}

// Mkdir publishes one fully configured directory. Its parent must already exist;
// existing destinations are never modified, including when their type differs.
func (r *Root) Mkdir(p string, o DirectoryOptions) (Node, error) {
	p, e := validWrite(p)
	if e != nil {
		return Node{}, e
	}
	if o.Ownership != nil && o.Ownership.Mode != "" {
		return Node{}, ErrInvalid
	}
	if e = validateOwnership(o.Ownership); e != nil {
		return Node{}, e
	}
	if o.ACL != nil {
		acls := *o.ACL
		o.ACL = &acls
		for _, target := range []**ACL{&acls.Access, &acls.Default} {
			if *target != nil {
				a, e := NormalizeACL(**target)
				if e != nil {
					return Node{}, e
				}
				*target = &a
			}
		}
	}
	if r.Config.ReadOnly {
		return Node{}, ErrDisabled
	}
	st, err := r.mkdir(p, o, nil)
	if err != nil {
		return Node{}, err
	}
	return r.describe(p, st), nil
}

func (r *Root) mkdir(p string, o DirectoryOptions, expectedParent os.FileInfo) (os.FileInfo, error) {
	if _, e := r.Files.Stat(p); e == nil {
		return nil, ErrPathConflict
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	parent, inherited, e := r.parentPermissions(p)
	aclUnsupported := errors.Is(e, ErrACLUnsupported)
	if e != nil && !aclUnsupported {
		return nil, e
	}
	if expectedParent != nil && (parent == nil || !os.SameFile(parent, expectedParent)) {
		return nil, ErrConflict
	}
	if parent == nil || !parent.IsDir() {
		return nil, fmt.Errorf("%w: parent must be an existing directory", ErrInvalid)
	}
	if aclUnsupported && o.ACL != nil && (o.ACL.Access != nil || o.ACL.Default != nil) {
		return nil, ErrACLUnsupported
	}
	temp := stage + "tmp-" + newID()
	if e = r.Files.Mkdir(temp, 0700); e != nil {
		return nil, e
	}
	// The private ancestor protects the directory even after its final ownership
	// and mode are installed. Cleanup is deliberately nonrecursive.
	defer r.Files.Remove(temp)
	f, e := r.Files.Open(temp, os.O_RDONLY, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	if e = r.prepareDirectory(f, parent, inherited, aclUnsupported, o); e != nil {
		return nil, e
	}
	if e = r.Files.SyncFile(f); e != nil {
		return nil, e
	}
	st, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if e = r.samePath(path.Dir(p), parent); e != nil {
		return nil, e
	}
	if e = r.Files.Rename(temp, p, false); e != nil {
		if errors.Is(e, os.ErrExist) {
			return nil, r.classifyPathConflict(p, e)
		}
		if errors.Is(e, os.ErrPermission) {
			return nil, ErrDirectoryPublish
		}
		if errors.Is(e, syscall.EXDEV) {
			return nil, ErrCrossDevice
		}
		return nil, e
	}
	return st, nil
}

func (r *Root) prepareDirectory(f *os.File, parent os.FileInfo, inherited ACL, aclUnsupported bool, o DirectoryOptions) error {
	st, e := f.Stat()
	if e != nil {
		return e
	}
	_, _, uid, gid, _ := r.Files.Identity(st)
	if r.execution != nil {
		uid, gid = r.execution.UID, r.execution.GID
	}
	mode := os.FileMode(0755)
	access := ACLFromMode(mode)
	defaults := inherited
	if len(inherited.Entries) != 0 {
		access = inheritACL(inherited, 0777)
		mode = aclMode(access)
	}
	if o.ACL != nil {
		if o.ACL.Access != nil {
			access = *o.ACL.Access
			mode = aclMode(access)
		}
		if o.ACL.Default != nil {
			defaults = *o.ACL.Default
		}
	}
	if parent.Mode()&os.ModeSetgid != 0 {
		_, _, _, gid, _ = r.Files.Identity(parent)
		mode |= os.ModeSetgid
	}
	if o.Ownership != nil {
		if o.Ownership.UID != nil {
			uid, gid = uint32(*o.Ownership.UID), uint32(*o.Ownership.GID)
		}
		if o.Ownership.DirMode != "" {
			n, _ := strconv.ParseUint(o.Ownership.DirMode, 8, 32)
			mode = FileMode(uint32(n))
		}
	}
	if e = r.chown(f, uid, gid); e != nil {
		return e
	}
	allowUnsupported := func(e error) error {
		if aclUnsupported && errors.Is(e, ErrACLUnsupported) {
			return nil
		}
		return e
	}
	// Always replace staging ACLs, including a default ACL inherited from the
	// private staging directory. No staging policy may leak into the target.
	if e = allowUnsupported(r.Files.SetACL(f, AccessACL, access)); e != nil {
		return e
	}
	if len(defaults.Entries) != 0 {
		e = r.Files.SetACL(f, DefaultACL, defaults)
	} else {
		e = r.Files.ClearDefaultACL(f)
	}
	if e = allowUnsupported(e); e != nil {
		return e
	}
	if e = r.chmod(f, mode); e != nil {
		return e
	}
	if aclUnsupported {
		return nil
	}
	// chmod changes only the owner, mask (or owning group), and other entries.
	want := aclWithMode(access, mode)
	for _, check := range []struct {
		scope ACLScope
		want  ACL
	}{{AccessACL, want}, {DefaultACL, defaults}} {
		got, e := r.Files.GetACL(f, check.scope)
		if e != nil {
			return e
		}
		if len(got.Entries) == 0 && len(check.want.Entries) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, check.want) {
			return fmt.Errorf("requested %s ACL was not applied: %w", check.scope, os.ErrPermission)
		}
	}
	return nil
}

func aclWithMode(a ACL, mode os.FileMode) ACL {
	a.Entries = append([]ACLEntry(nil), a.Entries...)
	hasMask := false
	for _, entry := range a.Entries {
		hasMask = hasMask || entry.Tag == ACLMask
	}
	for i := range a.Entries {
		entry := &a.Entries[i]
		switch entry.Tag {
		case ACLOwner:
			entry.Permissions = permissions(uint32(mode.Perm()) >> 6 & 7)
		case ACLMask:
			entry.Permissions = permissions(uint32(mode.Perm()) >> 3 & 7)
		case ACLOwningGroup:
			if !hasMask {
				entry.Permissions = permissions(uint32(mode.Perm()) >> 3 & 7)
			}
		case ACLOther:
			entry.Permissions = permissions(uint32(mode.Perm()) & 7)
		}
	}
	return a
}
