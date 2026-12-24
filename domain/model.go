package domain

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

var (
	ErrInvalid              = errors.New("invalid argument")
	ErrConflict             = errors.New("conflict")
	ErrDisabled             = errors.New("feature disabled")
	ErrLimit                = errors.New("limit exceeded")
	ErrACLUnsupported       = errors.New("POSIX ACLs are not supported by this filesystem")
	ErrExecutionInterrupted = errors.New("unix execution interrupted before publication")
	ErrExecutionCapacity    = errors.New("unix execution capacity exhausted")
	ErrInvalidACL           = fmt.Errorf("%w: invalid ACL", ErrInvalid)
)

type Ownership struct {
	UID     *int   `json:"uid,omitempty"`
	GID     *int   `json:"gid,omitempty"`
	Mode    string `json:"mode,omitempty"`
	DirMode string `json:"dirMode,omitempty"`
}

type WriteOptions struct {
	AccessACL *ACL       `json:"accessACL,omitempty"`
	Overwrite bool       `json:"overwrite,omitempty"`
	Ownership *Ownership `json:"ownership,omitempty"`
}

type Node struct {
	Type      string    `json:"type"`
	PathBytes string    `json:"pathBytes,omitempty"`
	Path      string    `json:"path"`
	Directory bool      `json:"directory"`
	Size      int64     `json:"size"`
	Modified  time.Time `json:"modified"`
	Mode      string    `json:"mode"`
	UID       uint32    `json:"uid"`
	GID       uint32    `json:"gid"`
}

type RootConfig struct {
	Path                 string
	ReadOnly, Execution  bool
	MaxEntries, MaxDepth int
	MaxCopyBytes         int64
}

type Root struct {
	Config    RootConfig
	Files     Files
	MaxBytes  int64
	control   *Root
	execution *ExecutionIdentity
	uploads   *uploads
}

// Files only opens beneath its root, rejecting symbolic links in every component.
type Files interface {
	ReopenUpload(string) (*os.File, error)
	Open(string, int, os.FileMode) (*os.File, error)
	Stat(string) (os.FileInfo, error)
	StatChild(*os.File, string) (os.FileInfo, error)
	Mkdir(string, os.FileMode) error
	Rename(string, string, bool) error
	Remove(string) error
	RemoveObserved(path string, parent, entry os.FileInfo) error
	Sync(string) error
	SyncFile(*os.File) error
	GetACL(*os.File, ACLScope) (ACL, error)
	SetACL(*os.File, ACLScope, ACL) error
	ClearDefaultACL(*os.File) error
	Identity(os.FileInfo) (uint64, uint64, uint32, uint32, uint64)
	Capacity() (string, uint64, uint64, error)
	Close() error
}

func copyStream(dst io.Writer, src io.Reader, max int64) (int64, error) {
	limit := max
	if max < int64(^uint64(0)>>1) {
		limit++
	}
	n, e := io.Copy(dst, io.LimitReader(src, limit))
	if e == nil && n > max {
		e = ErrLimit
	}
	return n, e
}
