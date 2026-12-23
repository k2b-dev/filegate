package apiv1

import (
	"encoding/base64"
	"time"
	"unicode/utf8"

	"github.com/k2b-dev/filegate/v8/domain"
)

type Node = domain.Node
type Upload = domain.Upload
type Ownership = domain.Ownership
type WriteOptions = domain.WriteOptions
type DirectoryOptions = domain.DirectoryOptions
type DirectoryACLs = domain.DirectoryACLs
type ACL = domain.ACL
type ACLEntry = domain.ACLEntry
type ACLScope = domain.ACLScope
type ACLTag = domain.ACLTag
type ACLPermissions = domain.ACLPermissions
type ExecutionIdentity = domain.ExecutionIdentity

const (
	AccessACL      = domain.AccessACL
	DefaultACL     = domain.DefaultACL
	ACLOwner       = domain.ACLOwner
	ACLUser        = domain.ACLUser
	ACLOwningGroup = domain.ACLOwningGroup
	ACLGroup       = domain.ACLGroup
	ACLMask        = domain.ACLMask
	ACLOther       = domain.ACLOther
)

type Error struct {
	Completed int    `json:"completed,omitempty"`
	Error     string `json:"error"`
	Message   string `json:"message"`
}

type System struct {
	Version          string `json:"version"`
	ReadOnly         bool   `json:"readOnly"`
	Execution        bool   `json:"execution"`
	Direct           bool   `json:"direct"`
	Tus              bool   `json:"tus"`
	MaintenanceError string `json:"maintenanceError,omitempty"`
}

type Path struct {
	Path      string `json:"path,omitempty"`
	PathBytes string `json:"pathBytes,omitempty"`
}

func Name(p string) Path {
	if utf8.ValidString(p) {
		return Path{Path: p}
	}
	return Path{PathBytes: base64.RawURLEncoding.EncodeToString([]byte(p))}
}

func (q Path) Decode() (string, error) {
	if q.PathBytes == "" {
		return domain.CleanPath(q.Path)
	}
	if q.Path != "" {
		return "", domain.ErrInvalid
	}
	p, e := base64.RawURLEncoding.Strict().DecodeString(q.PathBytes)
	if e != nil || len(p) == 0 {
		return "", domain.ErrInvalid
	}
	return domain.CleanPath(string(p))
}

type MkdirRequest struct {
	Path
	DirectoryOptions
}

type TransferRequest struct {
	Path
	Target    Path `json:"target"`
	Recursive bool `json:"recursive,omitempty"`
}

type LeaseOptions struct {
	ExpiresIn int `json:"expiresIn,omitempty"`
}

type DownloadRequest struct {
	Path
	LeaseOptions
}

type DirectRequest struct {
	Path
	Size *int64 `json:"size"`
	WriteOptions
	LeaseOptions
}

type DirectURL struct {
	URL     string    `json:"url"`
	Method  string    `json:"method"`
	Expires time.Time `json:"expires"`
}

type Created struct {
	ID string `json:"id"`
	DirectURL
	UploadExpires time.Time `json:"uploadExpires"`
}

type Capacity struct {
	Bytes     uint64 `json:"bytes"`
	Available uint64 `json:"available"`
}

type Page struct {
	Items []Node `json:"items"`
	Next  *int   `json:"next,omitempty"`
}

type StreamEntry struct {
	Entry   *Node  `json:"entry,omitempty"`
	Done    bool   `json:"done,omitempty"`
	Failure *Error `json:"failure,omitempty"`
}
