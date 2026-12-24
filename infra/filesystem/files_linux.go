//go:build linux

// Package filesystem implements descriptor-relative Linux filesystem access.
package filesystem

import (
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/k2b-dev/filegate/v8/domain"
	"golang.org/x/sys/unix"
)

type Files struct {
	dirty          map[int]*os.File
	workers        chan struct{}
	workerTimeout  time.Duration
	root           *os.File
	private        *os.File
	privateDev     uint64
	privateIno     uint64
	searchOnly     bool
	expected       map[string]inodeID
	protectPrivate bool
}

func Open(p string) (*Files, error) {
	fd, e := unix.Open(p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if e != nil {
		return nil, e
	}
	return &Files{workerTimeout: 30 * time.Second, workers: make(chan struct{}, 32), root: os.NewFile(uintptr(fd), p)}, nil
}

func (f *Files) Close() error {
	if f.private != nil {
		f.private.Close()
	}
	return f.root.Close()
}

func (f *Files) parent(p string) (*os.File, string, error) {
	if p == "" || strings.HasPrefix(p, "/") {
		return nil, "", os.ErrInvalid
	}
	parts := strings.Split(p, "/")
	base := f.root
	if strings.HasPrefix(p, ".filegate/") {
		if f.private == nil {
			return nil, "", os.ErrPermission
		}
		base = f.private
		parts = parts[1:]
	}
	fd, e := unix.FcntlInt(base.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if e != nil {
		return nil, "", e
	}
	for _, c := range parts[:len(parts)-1] {
		if c == ".." || c == "" {
			unix.Close(fd)
			return nil, "", os.ErrInvalid
		}
		if c == "." {
			continue
		}
		flags := unix.O_PATH
		next, e := unix.Openat(fd, c, flags|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if e != nil {
			return nil, "", e
		}
		if (f.private != nil || f.protectPrivate) && !strings.HasPrefix(p, ".filegate/") && p != ".filegate" {
			var st unix.Stat_t
			if e := unix.Fstat(next, &st); e != nil {
				unix.Close(next)
				return nil, "", e
			}
			if uint64(st.Dev) == f.privateDev && st.Ino == f.privateIno {
				unix.Close(next)
				return nil, "", os.ErrPermission
			}
		}
		fd = next
	}
	last := parts[len(parts)-1]
	if last == ".." || last == "" {
		unix.Close(fd)
		return nil, "", os.ErrInvalid
	}
	d := os.NewFile(uintptr(fd), "parent")
	if want, ok := f.expected[path.Dir(p)]; ok {
		got, e := directoryIdentity(d)
		if e != nil || got != want {
			d.Close()
			return nil, "", domain.ErrConflict
		}
	}
	return d, last, nil
}

func (f *Files) Open(p string, flag int, mode os.FileMode) (*os.File, error) {
	dir, name, e := f.parent(p)
	if e != nil {
		return nil, e
	}
	defer dir.Close()
	// Inspect a pinned descriptor before opening content, including device nodes.
	flags := flag | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if flag&unix.O_CREAT == 0 {
		flags = unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
	}
	fd, e := unix.Openat(int(dir.Fd()), name, flags, domain.UnixMode(mode))
	if e != nil {
		return nil, e
	}
	// The kernel has already resolved the entry. Keep user paths out of
	// descriptor names and any PathErrors produced by later operations.
	label := "entry"
	if privatePath(p) {
		label = privateDescriptor
	}
	o := os.NewFile(uintptr(fd), label)
	st, e := o.Stat()
	if e != nil || (flag&unix.O_PATH == 0 && !st.Mode().IsRegular() && !st.IsDir()) {
		o.Close()
		if e == nil {
			e = os.ErrInvalid
		}
		return nil, e
	}
	if (f.private != nil || f.protectPrivate) && !strings.HasPrefix(p, ".filegate/") && p != ".filegate" {
		dev, ino, _, _, _ := f.Identity(st)
		if dev == f.privateDev && ino == f.privateIno {
			o.Close()
			return nil, os.ErrPermission
		}
	}
	if flag&(unix.O_CREAT|unix.O_PATH) == 0 {
		defer o.Close()
		fd, e = unix.Open(fmt.Sprintf("/proc/self/fd/%d", fd), flag|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		if e != nil {
			return nil, e
		}
		return os.NewFile(uintptr(fd), label), nil
	}
	return o, nil
}

func (f *Files) Stat(p string) (os.FileInfo, error) {
	o, e := f.Open(p, unix.O_PATH, 0)
	if e != nil {
		return nil, e
	}
	defer o.Close()
	return o.Stat()
}

// StatChild uses a single component relative to a previously opened directory.
func (f *Files) StatChild(dir *os.File, name string) (os.FileInfo, error) {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return nil, os.ErrInvalid
	}
	child := Files{root: dir, protectPrivate: f.private != nil || f.protectPrivate, privateDev: f.privateDev, privateIno: f.privateIno}
	return child.Stat(name)
}

// Only the final parent of a mutation needs a syncable descriptor.
func (f *Files) mutationParent(p string) (*os.File, string, error) {
	d, n, err := f.parent(p)
	if err != nil || f.searchOnly {
		return d, n, err
	}
	defer d.Close()
	fd, err := unix.Openat(int(d.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", err
	}
	return os.NewFile(uintptr(fd), d.Name()), n, nil
}

func (f *Files) Mkdir(p string, mode os.FileMode) error {
	d, n, e := f.parent(p)
	if e != nil {
		return e
	}
	defer d.Close()
	return unix.Mkdirat(int(d.Fd()), n, domain.UnixMode(mode))
}

func (f *Files) Rename(a, b string, replace bool) error {
	ad, an, e := f.mutationParent(a)
	if e != nil {
		return e
	}
	defer ad.Close()
	bd, bn, e := f.mutationParent(b)
	if e != nil {
		return e
	}
	defer bd.Close()
	flags := uint(0)
	if !replace {
		flags = unix.RENAME_NOREPLACE
	}
	if e = unix.Renameat2(int(ad.Fd()), an, int(bd.Fd()), bn, flags); e != nil {
		return e
	}
	if f.searchOnly {
		return nil
	}
	if e = errors.Join(f.syncParent(bd, b), f.syncParent(ad, a)); e != nil {
		return fmt.Errorf("%w: %v", domain.ErrUncertain, e)
	}
	return nil
}

// Remove unlinks one entry only. The domain owns recursive work budgets.
func (f *Files) Remove(p string) error {
	return f.remove(p, nil, nil)
}

func (f *Files) observedID(st os.FileInfo) *inodeID {
	if st == nil {
		return nil
	}
	dev, ino, _, _, _ := f.Identity(st)
	return &inodeID{dev, ino}
}

func (f *Files) RemoveObserved(p string, parent, entry os.FileInfo) error {
	return f.remove(p, f.observedID(parent), f.observedID(entry))
}

func (f *Files) remove(p string, parent, entry *inodeID) error {
	d, n, e := f.mutationParent(p)
	if e != nil {
		return e
	}
	defer d.Close()
	if parent != nil {
		id, err := directoryIdentity(d)
		if err != nil {
			return err
		}
		if id != *parent {
			return domain.ErrConflict
		}
	}
	var st unix.Stat_t
	if e = unix.Fstatat(int(d.Fd()), n, &st, unix.AT_SYMLINK_NOFOLLOW); e != nil {
		return e
	}
	if entry != nil && (entry.Dev != uint64(st.Dev) || entry.Ino != st.Ino) {
		return domain.ErrConflict
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		e = unix.Unlinkat(int(d.Fd()), n, unix.AT_REMOVEDIR)
	} else {
		e = unix.Unlinkat(int(d.Fd()), n, 0)
	}
	if e != nil {
		return e
	}
	if f.searchOnly {
		return nil
	}
	if e = f.syncParent(d, p); e != nil {
		return fmt.Errorf("%w: %v", domain.ErrUncertain, e)
	}
	return nil
}

func (f *Files) SyncFile(file *os.File) error { return file.Sync() }

func (f *Files) Sync(p string) error {
	o, e := f.Open(p, os.O_RDONLY, 0)
	if e != nil {
		return e
	}
	defer o.Close()
	return o.Sync()
}

func (f *Files) Identity(st os.FileInfo) (uint64, uint64, uint32, uint32, uint64) {
	s := st.Sys().(*syscall.Stat_t)
	return uint64(s.Dev), s.Ino, s.Uid, s.Gid, uint64(s.Nlink)
}

func (f *Files) Capacity() (string, uint64, uint64, error) {
	var s unix.Statfs_t
	e := unix.Fstatfs(int(f.root.Fd()), &s)
	if e != nil {
		return "", 0, 0, e
	}
	st, e := f.root.Stat()
	if e != nil {
		return "", 0, 0, e
	}
	dev, _, _, _, _ := f.Identity(st)
	return fmt.Sprint(dev), s.Blocks * uint64(s.Bsize), s.Bavail * uint64(s.Bsize), nil
}

// AttachStage pins an existing, exclusively owned directory outside the exported tree.
func (f *Files) AttachStage(dir string) error {
	return f.stageDirectory(dir, true)
}

// CheckStage validates the layout without acquiring a running daemon's lock.
func (f *Files) CheckStage(dir string) error {
	return f.stageDirectory(dir, false)
}

func (f *Files) stageDirectory(dir string, attach bool) error {
	stage, err := Open(dir)
	if err != nil {
		return err
	}
	defer func() {
		if stage != nil {
			stage.Close()
		}
	}()
	st, err := stage.root.Stat()
	if err != nil {
		return err
	}
	dev, ino, uid, _, _ := f.Identity(st)
	root, err := f.root.Stat()
	if err != nil {
		return err
	}
	rootDev, rootIno, _, _, _ := f.Identity(root)
	if dev != rootDev || ino == rootIno || domain.UnixMode(st.Mode()) != 0700 || uid != uint32(os.Geteuid()) {
		return fmt.Errorf("staging_dir must be separate, on the same filesystem, daemon-owned and 0700")
	}
	var a, b unix.Statx_t
	for fd, out := range map[uintptr]*unix.Statx_t{f.root.Fd(): &a, stage.root.Fd(): &b} {
		if err := unix.Statx(int(fd), "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, out); err != nil {
			return err
		}
	}
	if a.Mask&unix.STATX_MNT_ID == 0 || b.Mask&unix.STATX_MNT_ID == 0 || a.Mnt_id != b.Mnt_id {
		return domain.ErrCrossDevice
	}
	if !attach {
		return nil
	}
	if err = unix.Flock(int(stage.root.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("staging_dir unavailable: %w", err)
	}
	f.private, f.privateDev, f.privateIno = stage.root, dev, ino
	stage = nil
	return nil
}

func (f *Files) ConfigureWorkers(n int, timeout time.Duration) {
	f.workers = make(chan struct{}, n)
	f.workerTimeout = timeout
}

// ReopenUpload restores service access if a crash happened between final
// chmod and rename. Only touch a private, singly linked, pinned data file.
func (f *Files) ReopenUpload(p string) (*os.File, error) {
	if f.private == nil || !strings.HasPrefix(p, ".filegate/filegate-v8/tus-") || !strings.HasSuffix(p, "/data/item") {
		return nil, os.ErrInvalid
	}
	pinned, err := f.Open(p, unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}
	defer pinned.Close()
	st, err := pinned.Stat()
	if err != nil {
		return nil, err
	}
	_, _, _, _, links := f.Identity(st)
	if !st.Mode().IsRegular() || links != 1 {
		return nil, domain.ErrDamaged
	}
	if st.Mode().Perm() != 0600 {
		if err = unix.Chmod(fmt.Sprintf("/proc/self/fd/%d", pinned.Fd()), 0600); err != nil {
			return nil, err
		}
	}
	return f.Open(p, os.O_RDWR, 0)
}

// BatchDirectorySync is scoped to one depth-first mutation. Keep at most one
// parent per depth plus staging. Never defer file data sync or upload records.
func (f *Files) BatchDirectorySync() (domain.Files, func() error) {
	view := *f
	view.dirty = make(map[int]*os.File)
	return &view, view.flush
}

func (f *Files) flush() error {
	var result error
	for k, d := range f.dirty {
		if err := errors.Join(d.Sync(), d.Close()); err != nil {
			result = domain.ErrUncertain
		}
		delete(f.dirty, k)
	}
	return result
}

func (f *Files) syncParent(d *os.File, child string) error {
	if f.dirty == nil {
		return d.Sync()
	}
	// Child paths are root-relative, so each slash adds one parent level.
	key := strings.Count(child, "/")
	if privatePath(child) {
		key = -1
	}
	var err error
	if prev := f.dirty[key]; prev != nil {
		a, e := directoryIdentity(prev)
		b, e2 := directoryIdentity(d)
		if e == nil && e2 == nil && a == b {
			return nil
		}
		err = errors.Join(prev.Sync(), prev.Close())
		delete(f.dirty, key)
	}
	fd, e := unix.FcntlInt(d.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if e != nil {
		return errors.Join(err, d.Sync())
	}
	f.dirty[key] = os.NewFile(uintptr(fd), "pending-sync")
	return err
}
