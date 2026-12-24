package domain

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
)

type ListingOptions struct {
	Sort   string
	Order  string
	Type   string
	Limit  int
	Offset int
}

func (n Node) RawPath() string {
	if n.PathBytes != "" {
		p, _ := base64.RawURLEncoding.DecodeString(n.PathBytes)
		return string(p)
	}
	return n.Path
}

type Page struct {
	Items      []Node `json:"items"`
	Next       *int   `json:"next,omitempty"`
	Incomplete bool   `json:"incomplete,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Skipped    int    `json:"skipped,omitempty"`
}

type traversal struct {
	recursive  bool
	copySource os.FileInfo
	search     *Page
	entries    int
}

// Only translate failures resolving a previously observed entry. Invalid
// input at the original request boundary must still be rejected as such.
func observedPathError(err error) error {
	if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) || errors.Is(err, os.ErrInvalid) {
		return ErrConflict
	}
	return err
}

func (r *Root) samePath(name string, pinned os.FileInfo) error {
	err := r.checkPath(name, pinned)
	if errors.Is(err, os.ErrNotExist) {
		return ErrConflict
	}
	return err
}

func (r *Root) checkPath(name string, pinned os.FileInfo) error {
	now, err := r.Files.Stat(name)
	if err == nil && !os.SameFile(now, pinned) {
		return ErrConflict
	}
	return observedPathError(err)
}

func (r *Root) Scan(ctx context.Context, base string, recursive bool, visit func(string, Node) error) error {
	return r.scan(ctx, base, traversal{recursive: recursive, entries: r.Config.MaxEntries}, func(p string, st os.FileInfo) error { return visit(p, r.describe(p, st)) })
}

// Every batch belongs to one open directory. A renamed or replaced parent
// invalidates the displayed paths even if its descriptor remains readable.
func (r *Root) scan(ctx context.Context, base string, t traversal, visit func(string, os.FileInfo) error) error {
	p, e := CleanPath(base)
	if e != nil {
		return e
	}
	var walk func(string, int, os.FileInfo) error
	walk = func(dir string, depth int, expected os.FileInfo) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > r.Config.MaxDepth {
			return ErrLimit
		}
		d, err := r.Files.Open(dir, os.O_RDONLY, 0)
		if err != nil && expected != nil {
			return observedPathError(err)
		}
		if err != nil {
			return err
		}
		defer d.Close()
		pinned, err := d.Stat()
		if err != nil {
			return err
		}
		if expected != nil && !os.SameFile(pinned, expected) {
			return ErrConflict
		}
		for {
			names, readErr := d.Readdirnames(128)
			for _, name := range names {
				if err := ctx.Err(); err != nil {
					return err
				}
				t.entries--
				if t.entries < 0 {
					return ErrLimit
				}
				child := path.Join(dir, name)
				if _, err := CleanPath(child); err != nil {
					if t.copySource != nil {
						return ErrConflict
					}
					continue
				}
				st, err := r.Files.StatChild(d, name)
				if err == nil {
					if err = visit(child, st); err != nil {
						return err
					}
					if t.recursive && st.IsDir() {
						err = walk(child, depth+1, st)
					}
				}
				if err == nil {
					continue
				}
				if t.search != nil && (errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrConflict) || errors.Is(err, os.ErrPermission)) {
					t.search.Skipped++
					t.search.Incomplete = true
					if errors.Is(err, os.ErrPermission) {
						t.search.Reason = "permission"
					} else {
						t.search.Reason = "changed"
					}
					continue
				}
				if t.copySource == nil && errors.Is(err, os.ErrNotExist) {
					continue
				}
				return err
			}
			if err := r.samePath(dir, pinned); err != nil {
				return err
			}
			if readErr == io.EOF {
				return nil
			}
			if readErr != nil {
				return readErr
			}
		}
	}
	return walk(p, 1, t.copySource)
}

// List collects at most one bounded observation. Each request reads the tree
// again, so a concurrent external rename may change page boundaries.
func (r *Root) List(ctx context.Context, p, query string, o ListingOptions, maxHits int) (Page, error) {
	var page Page
	if !slices.Contains([]string{"", "name", "size", "modified"}, o.Sort) || !slices.Contains([]string{"", "asc", "desc"}, o.Order) || !slices.Contains([]string{"", "file", "directory", "symlink", "special"}, o.Type) || o.Offset < 0 || o.Limit <= 0 {
		return Page{}, ErrInvalid
	}
	items := []Node{}
	q := strings.ToLower(query)
	t := traversal{recursive: q != "", entries: r.Config.MaxEntries}
	if q != "" {
		t.search = &page
	}
	err := r.scan(ctx, p, t, func(name string, st os.FileInfo) error {
		n := r.describe(name, st)
		if o.Type != "" && n.Type != o.Type {
			return nil
		}
		if q != "" && !strings.Contains(strings.ToLower(path.Base(name)), q) {
			return nil
		}
		if len(items) >= maxHits {
			return ErrLimit
		}
		items = append(items, n)
		return nil
	})
	if q != "" && (errors.Is(err, ErrLimit) || errors.Is(err, context.DeadlineExceeded)) {
		page.Incomplete = true
		page.Reason = "limit"
		if errors.Is(err, context.DeadlineExceeded) {
			page.Reason = "timeout"
		}
	} else if err != nil {
		return Page{}, err
	}
	slices.SortFunc(items, func(a, b Node) int {
		if o.Order == "desc" {
			a, b = b, a
		}
		var c int
		switch o.Sort {
		case "size":
			c = cmp.Compare(a.Size, b.Size)
		case "modified":
			c = a.Modified.Compare(b.Modified)
		}
		if c != 0 {
			return c
		}
		return strings.Compare(a.RawPath(), b.RawPath())
	})
	if err = ctx.Err(); err != nil && (q == "" || !errors.Is(err, context.DeadlineExceeded)) {
		return Page{}, err
	}
	items = items[min(o.Offset, len(items)):]
	page.Items = items[:min(o.Limit, len(items))]
	if len(items) > o.Limit {
		next := o.Offset + o.Limit
		page.Next = &next
	}
	return page, nil
}
