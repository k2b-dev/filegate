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
func (r *Root) mutationView(recursive bool) (*Root, func(*error)) {
	if batch, ok := r.Files.(interface{ BatchDirectorySync() (Files, func() error) }); ok && recursive {
		files, flush := batch.BatchDirectorySync()
		view := *r
		view.Files = files
		return &view, func(err *error) {
			if e := flush(); e != nil {
				*err = errors.Join(ErrUncertain, *err)
			}
		}
	}
	return r, func(*error) {}
}

func (r *Root) Copy(ctx context.Context, p, target string, recursive bool) (result Node, err error) {
	r, finish := r.mutationView(recursive)
	defer finish(&err)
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
	remaining := r.Config.MaxCopyBytes
	completed := 0
	copyOne := func(name, dest string, st os.FileInfo) (Node, error) {
		n := r.describe(name, st)
		if err := ctx.Err(); err != nil {
			return Node{}, err
		}
		switch n.Type {
		case "directory":
			if !recursive {
				return Node{}, ErrInvalid
			}
			return r.Mkdir(dest, DirectoryOptions{})
		case "file":
			if n.Size > remaining {
				return Node{}, ErrLimit
			}
			f, err := r.Open(name)
			if err != nil {
				return Node{}, err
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
				return r.samePath(name, st)
			})
			remaining -= node.Size
			return node, err
		default:
			return Node{}, ErrInvalid
		}
	}
	result, err = copyOne(p, target, source)
	if err != nil || !source.IsDir() {
		return result, err
	}
	completed++
	err = r.scan(ctx, p, traversal{recursive: true, copySource: source, entries: r.Config.MaxEntries}, func(name string, n os.FileInfo) error {
		_, e := copyOne(name, path.Join(target, strings.TrimPrefix(name, p+"/")), n)
		if e == nil {
			completed++
		}
		return e
	})
	if errors.Is(err, os.ErrNotExist) {
		err = ErrConflict
	}
	return result, partial(completed, err)
}

func (r *Root) Remove(ctx context.Context, p string, recursive bool) (err error) {
	r, finish := r.mutationView(recursive)
	defer finish(&err)
	p, err = r.mutable(p)
	if err != nil {
		return err
	}
	left := r.Config.MaxEntries
	completed := 0
	var remove func(string, int) error
	remove = func(name string, depth int) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if depth > r.Config.MaxDepth || left <= 0 {
			return ErrLimit
		}
		left--
		st, err := r.Files.Stat(name)
		if err != nil {
			return err
		}
		if st.IsDir() && recursive {
			d, err := r.Files.Open(name, os.O_RDONLY, 0)
			if err != nil {
				return err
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
					file, err := validWrite(path.Join(name, child))
					if err != nil {
						return ErrConflict
					}
					if err = r.samePath(name, pinned); err != nil {
						return err
					}
					if err = remove(file, depth+1); err != nil && !errors.Is(err, os.ErrNotExist) {
						return err
					}
				}
				if errors.Is(e, io.EOF) {
					break
				}
				if e != nil {
					return e
				}
			}
		}
		if err := r.checkPath(name, st); err != nil {
			return err
		}
		if err := r.Files.Remove(name); err != nil {
			return err
		}
		completed++
		return nil
	}
	err = remove(p, 1)
	return partial(completed, err)
}
