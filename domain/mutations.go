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
	n, err := r.Stat(p)
	if err != nil {
		return Node{}, err
	}
	if n.Type == "special" {
		return Node{}, ErrInvalid
	}
	if err = r.Files.Rename(p, target, false); err != nil {
		return Node{}, err
	}
	return r.Stat(target)
}

func (r *Root) Copy(ctx context.Context, p, target string, recursive bool) (Node, error) {
	p, err := validWrite(p)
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
	source, err := r.Stat(p)
	if err != nil {
		return Node{}, err
	}
	remaining := r.Config.MaxCopyBytes
	completed := 0
	copyOne := func(name, dest string, n Node) (Node, error) {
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
			limited := *r
			limited.MaxBytes = min(remaining, r.MaxBytes)
			node, err := limited.Put(ctx, dest, f, WriteOptions{})
			remaining -= node.Size
			return node, err
		default:
			return Node{}, ErrInvalid
		}
	}
	result, err := copyOne(p, target, source)
	if err != nil || !source.Directory {
		return result, err
	}
	completed++
	err = r.Scan(ctx, p, true, func(name string, n Node) error {
		_, e := copyOne(name, path.Join(target, strings.TrimPrefix(name, p+"/")), n)
		if e == nil {
			completed++
		}
		return e
	})
	return result, partial(completed, err)
}

func (r *Root) Remove(ctx context.Context, p string, recursive bool) error {
	p, err := r.mutable(p)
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
			for {
				names, e := d.Readdirnames(128)
				for _, child := range names {
					file, err := validWrite(path.Join(name, child))
					if err != nil {
						return err
					}
					if err = remove(file, depth+1); err != nil {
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
		if err := r.Files.Remove(name, false); err != nil {
			return err
		}
		completed++
		return nil
	}
	err = remove(p, 1)
	return partial(completed, err)
}
