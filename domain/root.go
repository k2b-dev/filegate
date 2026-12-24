package domain

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Private names are virtual. The adapter resolves them against a separate
// descriptor. The legacy directory in the public tree is never opened.
const stage = ".filegate/filegate-v8/"

func newID() string { return uuid.NewString() }

func CleanPath(p string) (string, error) {
	if strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) {
		return "", ErrInvalid
	}
	for _, part := range strings.Split(p, "/") {
		if len(part) > 255 || part == ".." || part == ".filegate" || strings.HasPrefix(part, ".fg-") {
			return "", ErrInvalid
		}
	}
	return path.Clean(p), nil
}

func validWrite(p string) (string, error) {
	p, e := CleanPath(p)
	if e != nil || p == "." {
		return "", ErrInvalid
	}
	return p, nil
}

func (r *Root) mutable(p string) (string, error) {
	if r.Config.ReadOnly {
		return "", ErrDisabled
	}
	return validWrite(p)
}

func (r *Root) describe(p string, st os.FileInfo) Node {
	_, _, uid, gid, _ := r.Files.Identity(st)
	n := Node{Path: p, UID: uid, GID: gid, Directory: st.IsDir(), Size: st.Size(), Modified: st.ModTime().UTC(), Mode: fmt.Sprintf("%04o", UnixMode(st.Mode()))}
	if !utf8.ValidString(p) {
		n.PathBytes = base64.RawURLEncoding.EncodeToString([]byte(p))
		n.Path = strings.ToValidUTF8(p, "�")
	}
	switch {
	case st.IsDir():
		n.Type = "directory"
		n.Size = 0
	case st.Mode().IsRegular():
		n.Type = "file"
	case st.Mode()&os.ModeSymlink != 0:
		n.Type = "symlink"
	default:
		n.Type = "special"
	}
	return n
}

func (r *Root) describeFile(p string, f *os.File) (Node, error) {
	st, err := f.Stat()
	if err != nil {
		return Node{}, err
	}
	return r.describe(p, st), nil
}

func (r *Root) Stat(p string) (Node, error) {
	p, err := CleanPath(p)
	if err != nil {
		return Node{}, err
	}
	st, err := r.Files.Stat(p)
	if err != nil {
		return Node{}, err
	}
	return r.describe(p, st), nil
}

func (r *Root) Open(p string) (*os.File, error) {
	p, err := CleanPath(p)
	if err != nil {
		return nil, err
	}
	f, err := r.Files.Open(p, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		if err == nil {
			err = ErrInvalid
		}
		return nil, err
	}
	return f, nil
}

func ValidateOptions(o WriteOptions) error {
	if o.Ownership != nil && o.Ownership.DirMode != "" {
		return ErrInvalid
	}
	if o.AccessACL != nil {
		if _, err := NormalizeACL(*o.AccessACL); err != nil {
			return err
		}
	}
	return validateOwnership(o.Ownership)
}

func (r *Root) WriteTarget(p string, o WriteOptions) (string, error) {
	p, err := r.mutable(p)
	if err != nil {
		return "", err
	}
	if err = ValidateOptions(o); err != nil {
		return "", err
	}
	if o.Overwrite && (o.Ownership != nil || o.AccessACL != nil) {
		return "", ErrInvalid
	}
	return p, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (c contextReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.reader.Read(b)
}

func (r *Root) Put(ctx context.Context, p string, body io.Reader, o WriteOptions) (Node, error) {
	return r.put(ctx, p, body, o, nil)
}
func (r *Root) put(ctx context.Context, p string, body io.Reader, o WriteOptions, check func() error) (Node, error) {
	p, err := r.WriteTarget(p, o)
	if err != nil {
		return Node{}, err
	}
	tmp := stage + "tmp-" + newID()
	f, err := r.Files.Open(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return Node{}, err
	}
	defer r.Files.Remove(tmp)
	defer f.Close()
	if _, err = copyStream(f, contextReader{ctx, body}, r.MaxBytes); err != nil {
		return Node{}, err
	}
	if err = ctx.Err(); err != nil {
		return Node{}, err
	}
	if check != nil {
		if err = check(); err != nil {
			return Node{}, err
		}
	}
	n, _, err := r.publish(tmp, p, f, o)
	return n, err
}

// The caller owns an unpublished inode. No network read or data copy occurs
// during publication. Rename, not the existence check, enforces no-replace.
// The second result distinguishes preparation failures from a lost rename reply.
func (r *Root) publish(tmp, p string, f *os.File, o WriteOptions) (node Node, renameAttempted bool, err error) {
	// Flush bulk data before sampling live permissions.
	if o.Overwrite {
		if err := r.Files.SyncFile(f); err != nil {
			return Node{}, false, err
		}
	}
	parent, err := r.Files.Stat(path.Dir(p))
	if err != nil {
		return Node{}, false, err
	}
	st, err := r.Files.Stat(p)
	exists := err == nil
	if exists && (!o.Overwrite || !st.Mode().IsRegular()) {
		return Node{}, false, ErrPathConflict
	}
	if !exists && !errors.Is(err, os.ErrNotExist) {
		return Node{}, false, err
	}
	if err = r.preparePublication(p, f, exists, o.Ownership, o.AccessACL); err != nil {
		return Node{}, false, err
	}
	if err = r.Files.SyncFile(f); err != nil {
		return Node{}, false, err
	}
	n, err := r.describeFile(p, f)
	if err != nil {
		return Node{}, false, err
	}
	if err = r.samePath(path.Dir(p), parent); err != nil {
		return Node{}, false, err
	}
	if exists {
		if err = r.samePath(p, st); err != nil {
			return Node{}, false, err
		}
	}
	if err = r.Files.Rename(tmp, p, exists); err != nil {
		if errors.Is(err, os.ErrExist) {
			return Node{}, true, ErrPathConflict
		}
		return Node{}, true, err
	}
	return n, true, nil
}
