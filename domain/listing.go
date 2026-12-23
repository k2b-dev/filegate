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

// Scan visits children in filesystem order. Count even skipped names and
// never traverse a link. An interrupted enumeration is not a complete result.
func (r *Root) Scan(ctx context.Context, base string, recursive bool, visit func(string, Node) error) error {
	p, e := CleanPath(base)
	if e != nil {
		return e
	}
	left := r.Config.MaxEntries
	var walk func(string, int) error
	walk = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > r.Config.MaxDepth {
			return ErrLimit
		}
		d, err := r.Files.Open(dir, os.O_RDONLY, 0)
		if err != nil {
			return err
		}
		defer d.Close()
		for {
			names, err := d.Readdirnames(128)
			for _, name := range names {
				if err := ctx.Err(); err != nil {
					return err
				}
				left--
				if left < 0 {
					return ErrLimit
				}
				child := path.Join(dir, name)
				if _, err := CleanPath(child); err != nil {
					continue
				}
				n, err := r.Stat(child)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
				if err = visit(child, n); err != nil {
					return err
				}
				if recursive && n.Directory {
					if err = walk(child, depth+1); err != nil {
						return err
					}
				}
			}
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	return walk(p, 1)
}

// List collects at most one bounded observation. Each request reads the tree
// again, so a concurrent external rename may change page boundaries.
func (r *Root) List(ctx context.Context, p, query string, o ListingOptions, maxHits int) ([]Node, bool, error) {
	if !slices.Contains([]string{"", "name", "size", "modified"}, o.Sort) || !slices.Contains([]string{"", "asc", "desc"}, o.Order) || !slices.Contains([]string{"", "file", "directory", "symlink", "special"}, o.Type) || o.Offset < 0 || o.Limit <= 0 {
		return nil, false, ErrInvalid
	}
	items := []Node{}
	q := strings.ToLower(query)
	err := r.Scan(ctx, p, q != "", func(name string, n Node) error {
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
	if err != nil {
		return nil, false, err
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
	if err = ctx.Err(); err != nil {
		return nil, false, err
	}
	items = items[min(o.Offset, len(items)):]
	return items[:min(o.Limit, len(items))], len(items) > o.Limit, nil
}
