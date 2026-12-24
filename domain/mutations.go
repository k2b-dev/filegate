package domain

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"strings"
)

// PartialError counts completed mutations. It never authorizes a rollback
// through public paths that may already refer to externally replaced files.
type PartialError struct {
	Completed int
	Cause     error
}

func (e *PartialError) Error() string { return "incomplete recursive operation" }
func (e *PartialError) Unwrap() error { return e.Cause }
func partial(count int, err error) error {
	if err == nil || count == 0 {
		return err
	}
	return &PartialError{count, err}
}

func (r *Root) Move(p, target string) (Node, error) {
	p, err := r.mutable(p)
	if err != nil {
		return Node{}, err
	}
	target, err = r.mutable(target)
	if err != nil {
		return Node{}, err
	}
	if p == target || strings.HasPrefix(target, p+"/") {
		return Node{}, ErrInvalid
	}
	original, err := r.Files.Stat(p)
	if err != nil {
		return Node{}, err
	}
	if r.describe(p, original).Type == "special" {
		return Node{}, ErrInvalid
	}
	if err = r.Files.Rename(p, target, false); err != nil {
		return Node{}, err
	}
	st, err := r.Files.Stat(target)
	if err != nil || !os.SameFile(original, st) {
		return Node{}, ErrUncertain
	}
	return r.describe(target, st), nil
}

// A recursive operation always flushes pinned parents, including after a
// partial failure. Adapters without batching sync each mutation immediately.
func (r *Root) mutationView(recursive bool) (*Root, func() error) {
	if batch, ok := r.Files.(interface{ BatchDirectorySync() (Files, func() error) }); ok && recursive {
		files, flush := batch.BatchDirectorySync()
		view := *r
		view.Files = files
		return &view, flush
	}
	return r, func() error { return nil }
}

func finishMutation(flush func() error, completed *int, err *error) {
	if e := flush(); e != nil {
		*err = errors.Join(ErrUncertain, *err, e)
	}
	*err = partial(*completed, *err)
}

func (r *Root) Copy(ctx context.Context, p, target string, recursive bool) (result Node, err error) {
	r, flush := r.mutationView(recursive)
	completed := 0
	defer finishMutation(flush, &completed, &err)
	p, err = validWrite(p)
	if err != nil {
		return Node{}, err
	}
	target, err = r.mutable(target)
	if err != nil {
		return Node{}, err
	}
	if p == target || strings.HasPrefix(target, p+"/") {
		return Node{}, ErrInvalid
	}
	source, err := r.Files.Stat(p)
	if err != nil {
		return Node{}, err
	}
	// Capture the inode before publication, never by looking up the new path.
	// At most one entry per directory in the bounded traversal.
	created := make(map[string]os.FileInfo)
	remaining := r.Config.MaxCopyBytes
	copyOne := func(name, dest string, st os.FileInfo) (Node, error) {
		n := r.describe(name, st)
		if err := ctx.Err(); err != nil {
			return Node{}, err
		}
		parent := path.Dir(dest)
		expected := created[parent]
		if expected != nil {
			if err := r.samePath(parent, expected); err != nil {
				return Node{}, err
			}
		}
		switch n.Type {
		case "directory":
			if !recursive {
				return Node{}, ErrInvalid
			}
			dir, err := r.mkdir(dest, DirectoryOptions{}, expected)
			if err != nil {
				return Node{}, err
			}
			created[dest] = dir
			return r.describe(dest, dir), nil
		case "file":
			if n.Size > remaining {
				return Node{}, ErrLimit
			}
			f, err := r.Open(name)
			if err != nil {
				// Stat observed a regular file. A type change here is a conflict,
				// unlike a symlink already present at the start of the operation.
				if errors.Is(err, ErrInvalid) || errors.Is(err, os.ErrNotExist) {
					return Node{}, ErrConflict
				}
				return Node{}, observedPathError(err)
			}
			defer f.Close()
			opened, err := f.Stat()
			if err != nil {
				return Node{}, err
			}
			if !os.SameFile(opened, st) {
				return Node{}, ErrConflict
			}
			limited := *r
			limited.MaxBytes = min(remaining, r.MaxBytes)
			node, err := limited.put(ctx, dest, f, WriteOptions{}, func() error {
				now, e := f.Stat()
				if e != nil {
					return e
				}
				if now.Size() != st.Size() || !now.ModTime().Equal(st.ModTime()) {
					return ErrConflict
				}
				if expected != nil {
					if err := r.samePath(parent, expected); err != nil {
						return err
					}
				}
				return r.samePath(name, st)
			})
			remaining -= node.Size
			return node, err
		default:
			return Node{}, ErrInvalid
		}
	}
	result, err = copyOne(p, target, source)
	if err != nil {
		return result, err
	}
	completed++
	if !source.IsDir() {
		return result, nil
	}
	err = r.scan(ctx, p, traversal{recursive: true, copySource: source, entries: r.Config.MaxEntries}, func(name string, n os.FileInfo) error {
		_, e := copyOne(name, path.Join(target, strings.TrimPrefix(name, p+"/")), n)
		if e == nil {
			completed++
		}
		return e
	})
	if err == nil {
		// Also detect a replacement during the final child or of an empty directory.
		for dest, dir := range created {
			if err = ctx.Err(); err != nil {
				break
			}
			if err = r.samePath(dest, dir); err != nil {
				break
			}
		}
	}
	err = observedPathError(err)
	if errors.Is(err, os.ErrNotExist) {
		err = ErrConflict
	}
	return result, err
}

func (r *Root) Remove(ctx context.Context, p string, recursive bool) (err error) {
	r, flush := r.mutationView(recursive)
	completed := 0
	defer finishMutation(flush, &completed, &err)
	p, err = r.mutable(p)
	if err != nil {
		return err
	}
	left := r.Config.MaxEntries
	root, err := r.Files.Stat(p)
	if err != nil {
		return err
	}
	var remove func(string, int, os.FileInfo, os.FileInfo) error
	remove = func(name string, depth int, parent, st os.FileInfo) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if st.IsDir() && recursive {
			if depth > r.Config.MaxDepth {
				return ErrLimit
			}
			d, err := r.Files.Open(name, os.O_RDONLY, 0)
			if err != nil {
				return observedPathError(err)
			}
			defer d.Close()
			pinned, e := d.Stat()
			if e != nil {
				return e
			}
			if !os.SameFile(st, pinned) {
				return ErrConflict
			}
			for {
				names, e := d.Readdirnames(128)
				for _, child := range names {
					if err := ctx.Err(); err != nil {
						return err
					}
					if left <= 0 {
						return ErrLimit
					}
					left--
					file, err := validWrite(path.Join(name, child))
					if err != nil {
						return ErrConflict
					}
					if err = r.samePath(name, pinned); err != nil {
						return err
					}
					// Observe children through the directory we enumerated. A fresh
					// path lookup could adopt an unrelated replacement subtree.
					entry, err := r.Files.StatChild(d, child)
					if err == nil {
						err = remove(file, depth+1, pinned, entry)
					}
					if err != nil && !errors.Is(err, os.ErrNotExist) {
						return observedPathError(err)
					}
				}
				if errors.Is(e, io.EOF) {
					break
				}
				if e != nil {
					return e
				}
			}
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if err := r.checkPath(name, st); err != nil {
			return err
		}
		if err := r.Files.RemoveObserved(name, parent, st); err != nil {
			return observedPathError(err)
		}
		completed++
		return nil
	}
	return remove(p, 1, nil, root)
}
