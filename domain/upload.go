package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

var (
	errTree           = errors.New("staged upload belongs to another tree")
	ErrUploadCapacity = errors.New("upload capacity exhausted")
	ErrOffset         = errors.New("upload offset mismatch")
	ErrBusy           = errors.New("upload busy")
	ErrDamaged        = errors.New("damaged staging record")
)

type Upload struct {
	ID      string    `json:"id"`
	Size    int64     `json:"size"`
	Offset  int64     `json:"offset"`
	Expires time.Time `json:"expires"`
}

type record struct {
	Upload
	Tree                   string
	CreatorUID, CreatorGID uint32
	Path                   []byte
	Identity               *ExecutionIdentity
	Options                WriteOptions
}

type UploadLimits struct {
	Count    int           `yaml:"max_uploads"`
	Bytes    int64         `yaml:"max_bytes"`
	Lifetime time.Duration `yaml:"lifetime"`
}

type uploads struct {
	UploadLimits
	now      func() time.Time
	mu       sync.Mutex // membership and reservations only, never covers I/O
	active   map[string]*pending
	reserved int64
	isolated int
	cleanup  map[string]bool
}

type pending struct {
	mu sync.Mutex
	record
	removed   bool
	needsSync bool
	reading   sync.Mutex
	incoming  *incoming
}
type incoming struct {
	confirmed Upload
	identity  *ExecutionIdentity
	interrupt func() <-chan struct{}
}

// UploadReceiver is confined to private upload IDs. These requests only
// compare the signed identity. Opening public paths and committing still
// require a credentialed worker.
type UploadReceiver interface {
	Upload(string) (Upload, error)
	InterruptReceive(context.Context, string, *int64) error
	Append(context.Context, string, int64, int64, io.Reader) (Upload, error)
}

func (r *Root) Receiver(actor *ExecutionIdentity) (UploadReceiver, error) {
	identity, err := NormalizeExecution(actor)
	if err != nil {
		return nil, err
	}
	view := *r.Service()
	if identity != nil && !view.Config.Execution || view.Config.ReadOnly || view.uploads == nil {
		return nil, ErrDisabled
	}
	view.execution = identity
	return struct{ UploadReceiver }{&view}, nil
}

func (r *Root) Service() *Root {
	if r.control != nil {
		return r.control
	}
	return r
}

func (r *Root) Binding() (string, error) {
	st, err := r.Service().Files.Stat(".")
	if err != nil {
		return "", err
	}
	dev, ino, _, _, _ := r.Files.Identity(st)
	return fmt.Sprintf("%d:%d:%s", dev, ino, r.Config.Path), nil
}

// Staging and data are required to share one mount. Its device number
// may change after a reboot, even when both directories are unchanged.
func (r *Root) persistentTree() (string, error) {
	st, err := r.Service().Files.Stat(".")
	if err != nil {
		return "", err
	}
	_, ino, _, _, _ := r.Files.Identity(st)
	return fmt.Sprintf("%d:%s", ino, r.Config.Path), nil
}

func (r *Root) UploadMax() int64 {
	if r.uploads == nil {
		return r.MaxBytes
	}
	return min(r.MaxBytes, r.uploads.Bytes)
}

// Do not log paths or raw errors from stored records.
func (u *uploads) isolate(id string, err error) {
	u.mu.Lock()
	u.isolated++
	u.mu.Unlock()
	reason := "private storage error"
	switch {
	case errors.Is(err, errTree):
		reason = "tree mismatch"
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrDamaged):
		reason = "invalid upload record or data"
	case errors.Is(err, os.ErrNotExist):
		reason = "missing private data"
	case errors.Is(err, os.ErrPermission):
		reason = "permission denied"
	}
	slog.Warn("isolated staged upload", "id", id, "reason", reason)
}

func (r *Root) MaintenanceError() string {
	u := r.uploads
	if u == nil {
		return ""
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.isolated > 0 || len(u.cleanup) > 0 {
		return fmt.Sprintf("isolated uploads: %d, cleanup pending: %d", u.isolated, len(u.cleanup))
	}
	return ""
}

// Only adopt a directory we initialized ourselves. A pre-existing directory
// with an unrelated layout must never become the target of startup cleanup.
func ensurePrivate(f Files) error {
	dir := strings.TrimSuffix(stage, "/")
	marker := stage + ".filegate-v8"
	if err := f.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := f.Stat(dir)
	if err != nil {
		return err
	}
	_, _, uid, _, _ := f.Identity(st)
	if !st.IsDir() || UnixMode(st.Mode()) != 0700 || uid != uint32(os.Geteuid()) {
		return os.ErrPermission
	}
	m, err := f.Stat(marker)
	if errors.Is(err, os.ErrNotExist) {
		d, e := f.Open(dir, os.O_RDONLY, 0)
		if e != nil {
			return e
		}
		defer d.Close()
		if _, e = d.Readdirnames(1); e != io.EOF {
			return ErrDamaged
		}
		markerFile, e := f.Open(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		return errors.Join(markerFile.Sync(), markerFile.Close(), d.Sync(), f.Sync(".filegate/."))
	}
	if err != nil || !m.Mode().IsRegular() || m.Size() != 0 {
		return ErrDamaged
	}
	return nil
}

// Remove only known, private work files. Unknown children prevent rmdir.
func removeUpload(f Files, dir string) error {
	for _, part := range []string{"/record", "/pending", "/data/item", "/data", ""} {
		if err := f.Remove(dir + part); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Start opens only Filegate's private work area. No state is needed for reads.
// The work directory is exclusive. A restart cannot race an active writer.
func (r *Root) Start(limits UploadLimits, now func() time.Time) error {
	if r.Config.ReadOnly {
		if limits.Count != 0 {
			return ErrInvalid
		}
		return nil
	}
	if err := ensurePrivate(r.Files); err != nil {
		return err
	}
	// Exercise the actual filesystem operation before accepting a large upload.
	probe := stage + "tmp-" + newID()
	if err := r.Files.Mkdir(probe, 0700); err != nil {
		return err
	}
	target := stage + "tmp-" + newID()
	if err := r.Files.Rename(probe, target, false); err != nil {
		_ = r.Files.Remove(probe)
		return fmt.Errorf("atomic no-replace rename unavailable: %w", err)
	}
	if err := r.Files.Remove(target); err != nil {
		return err
	}
	if limits.Count > 0 {
		if limits.Bytes <= 0 || limits.Lifetime <= 0 {
			return ErrInvalid
		}
		r.uploads = &uploads{UploadLimits: limits, now: now, active: make(map[string]*pending), cleanup: make(map[string]bool)}
	}
	dir, err := r.Files.Open(stage+".", os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		names, err := dir.Readdirnames(64)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			id, ok := strings.CutPrefix(name, "tus-")
			if !ok {
				switch {
				case strings.HasPrefix(name, "exec-"):
					id = strings.TrimPrefix(name, "exec-")
				case strings.HasPrefix(name, "tmp-"):
					id = strings.TrimPrefix(name, "tmp-")
				default:
					continue
				}
			}
			if u, e := uuid.Parse(id); e != nil || u.String() != id {
				continue
			}
			if !ok {
				if strings.HasPrefix(name, "exec-") {
					if e := r.Files.Remove(stage + name + "/item"); e != nil && !errors.Is(e, os.ErrNotExist) {
						return e
					}
				}
				if err := r.Files.Remove(stage + name); err != nil {
					return err
				}
				continue
			}
			if r.uploads != nil {
				if err := r.restoreUpload(id); err != nil {
					r.uploads.isolate(id, err)
				}
			}
		}
	}
}

func uploadDir(id string) string { return stage + "tus-" + id }
func dataName(id string) string  { return uploadDir(id) + "/data/item" }

func (r *Root) restoreUpload(id string) error {
	dir := uploadDir(id)
	f, err := r.Files.Open(dir+"/record", os.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return removeUpload(r.Files, dir)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var rec record
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if d.Decode(&rec) != nil || d.Decode(&struct{}{}) != io.EOF || rec.ID != id || rec.Offset < 0 || rec.Size < rec.Offset || rec.Expires.IsZero() || rec.Options.Overwrite {
		return ErrDamaged
	}
	bind, err := r.persistentTree()
	if err != nil {
		return err
	}
	if bind != rec.Tree {
		return errTree
	}
	if _, err = r.WriteTarget(string(rec.Path), rec.Options); err != nil {
		return err
	}
	if _, err = NormalizeExecution(rec.Identity); err != nil {
		return err
	}
	if !rec.Expires.After(r.uploads.now()) {
		return removeUpload(r.Files, dir)
	}
	data, err := r.Files.ReopenUpload(dataName(id))
	if errors.Is(err, os.ErrNotExist) && rec.Offset == rec.Size {
		// A rename may have completed before the response. Never replay it.
		return removeUpload(r.Files, dir)
	}
	if err != nil {
		return err
	}
	defer data.Close()
	st, err := data.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() < rec.Offset {
		return ErrDamaged
	}
	if st.Size() > rec.Offset {
		if err = data.Truncate(rec.Offset); err != nil {
			return err
		}
	}
	p, err := r.uploads.reserve(rec, true)
	if err == nil {
		p.mu.Unlock()
	}
	return err
}

func (u *uploads) reserve(rec record, restore bool) (*pending, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !restore && (len(u.active) >= u.Count || rec.Size > u.Bytes-u.reserved) {
		return nil, ErrUploadCapacity
	}
	if rec.Size > 1<<63-1-u.reserved {
		return nil, ErrDamaged
	}
	if u.active[rec.ID] != nil {
		return nil, ErrConflict
	}
	p := &pending{record: rec}
	p.mu.Lock()
	u.active[rec.ID] = p
	u.reserved += rec.Size
	return p, nil
}

func (u *uploads) forget(p *pending) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.active, p.ID)
	delete(u.cleanup, p.ID)
	u.reserved -= p.Size
	p.removed = true
}

// Data must be synced before advancing this record. An interrupted append
// leaves an unacknowledged tail which is truncated before the next write.
func (r *Root) save(rec record) error {
	dir := uploadDir(rec.ID)
	tmp := dir + "/pending"
	f, err := r.Files.Open(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(rec)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return r.Files.Rename(tmp, dir+"/record", true)
}

func (r *Root) CreateUpload(path string, size int64, o WriteOptions) (Upload, error) {
	u := r.uploads
	if u == nil {
		return Upload{}, ErrDisabled
	}
	if size < 0 || size > r.UploadMax() {
		return Upload{}, ErrLimit
	}
	path, err := r.WriteTarget(path, o)
	if err != nil {
		return Upload{}, err
	}
	if o.Overwrite {
		return Upload{}, ErrInvalid
	}
	bind, err := r.persistentTree()
	if err != nil {
		return Upload{}, err
	}
	rec := record{Upload: Upload{ID: newID(), Size: size, Expires: u.now().Add(u.Lifetime).UTC()}, Tree: bind, Path: []byte(path), Identity: r.Execution(), Options: o}
	p, err := u.reserve(rec, false)
	if errors.Is(err, ErrUploadCapacity) {
		// Failures on unrelated IDs belong to maintenance. Always recheck capacity.
		_ = r.Service().Cleanup()
		p, err = u.reserve(rec, false)
	}
	if err != nil {
		return Upload{}, err
	}
	defer p.mu.Unlock()
	dir := uploadDir(rec.ID)
	fs := r.Service().Files
	if err = fs.Mkdir(dir, 0700); err != nil {
		u.forget(p)
		return Upload{}, err
	}
	done := false
	defer func() {
		if !done {
			u.forget(p)
			_ = r.Service().discard(rec.ID)
		}
	}()
	if err = fs.Mkdir(dir+"/data", 0700); err != nil {
		return Upload{}, err
	}
	f, err := fs.Open(dataName(rec.ID), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return Upload{}, err
	}
	st, statErr := f.Stat()
	if statErr != nil {
		f.Close()
		return Upload{}, statErr
	}
	_, _, rec.CreatorUID, rec.CreatorGID, _ = fs.Identity(st)
	p.record = rec
	if err = errors.Join(f.Sync(), f.Close()); err != nil {
		return Upload{}, err
	}
	if err = fs.Sync(dir + "/data"); err != nil {
		return Upload{}, err
	}
	if err = r.Service().save(rec); err != nil {
		return Upload{}, err
	}
	if err = fs.Sync(stage + "."); err != nil {
		return Upload{}, err
	}
	done = true
	return rec.Upload, nil
}

func (r *Root) lookup(id string) (*pending, error) {
	u := r.uploads
	if u == nil {
		return nil, ErrDisabled
	}
	u.mu.Lock()
	p := u.active[id]
	u.mu.Unlock()
	if p == nil {
		return nil, os.ErrNotExist
	}
	return p, nil
}
func (r *Root) acquire(id string) (*pending, error) {
	p, err := r.lookup(id)
	if err != nil {
		return nil, err
	}
	if !p.mu.TryLock() {
		return nil, ErrBusy
	}
	if p.removed || !p.Expires.After(r.uploads.now()) {
		p.mu.Unlock()
		return nil, os.ErrNotExist
	}
	if !sameExecution(r.execution, p.Identity) {
		p.mu.Unlock()
		return nil, os.ErrPermission
	}
	if p.needsSync {
		if err := r.Service().Files.Sync(uploadDir(id)); err != nil {
			p.mu.Unlock()
			return nil, ErrUncertain
		}
		p.needsSync = false
	}
	return p, nil
}

func (r *Root) Upload(id string) (Upload, error) {
	p, err := r.lookup(id)
	if err != nil {
		return Upload{}, err
	}
	p.reading.Lock()
	in := p.incoming
	p.reading.Unlock()
	if in != nil {
		if !sameExecution(r.execution, in.identity) {
			return Upload{}, os.ErrPermission
		}
		if !in.confirmed.Expires.After(r.uploads.now()) {
			return Upload{}, ErrBusy
		}
		return in.confirmed, nil
	}
	p, err = r.acquire(id)
	if err != nil {
		return Upload{}, err
	}
	defer p.mu.Unlock()
	return p.Upload, nil
}

// InterruptReceive only interrupts a body read. HEAD, disk sync and
// publication never cancel a writer. A nil offset is an explicit abort.
func (r *Root) InterruptReceive(ctx context.Context, id string, offset *int64) error {
	p, err := r.lookup(id)
	if err != nil {
		return err
	}
	p.reading.Lock()
	in := p.incoming
	if in == nil || in.interrupt == nil {
		p.reading.Unlock()
		return nil
	}
	if !sameExecution(r.execution, in.identity) {
		p.reading.Unlock()
		return os.ErrPermission
	}
	if offset != nil && *offset != in.confirmed.Offset {
		p.reading.Unlock()
		return ErrOffset
	}
	done := in.interrupt()
	p.reading.Unlock()
	select {
	case <-ctx.Done():
		return ErrBusy
	case <-done:
		return nil
	}
}

func (r *Root) Append(ctx context.Context, id string, offset, length int64, reader io.Reader) (Upload, error) {
	p, err := r.acquire(id)
	if err != nil {
		return Upload{}, err
	}
	defer p.mu.Unlock()
	if offset != p.Offset {
		return p.Upload, ErrOffset
	}
	if length > p.Size-offset {
		return p.Upload, ErrLimit
	}
	f, err := r.Files.Open(dataName(id), os.O_RDWR, 0)
	if err != nil {
		return p.Upload, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return p.Upload, err
	}
	if st.Size() < offset {
		return p.Upload, ErrDamaged
	}
	if st.Size() > offset {
		if err = f.Truncate(offset); err != nil {
			return p.Upload, err
		}
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return p.Upload, err
	}
	in := &incoming{confirmed: p.Upload, identity: p.Identity}
	if b, ok := reader.(interface{ Interrupt() <-chan struct{} }); ok {
		in.interrupt = b.Interrupt
	}
	p.reading.Lock()
	p.incoming = in
	p.reading.Unlock()

	n, err := func() (int64, error) {
		defer func() { p.reading.Lock(); p.incoming = nil; p.reading.Unlock() }()
		body := contextReader{ctx, reader}
		n, err := io.Copy(f, io.LimitReader(body, p.Size-offset))
		if err == nil && length < 0 && n == p.Size-offset {
			var extra [1]byte
			count, e := io.ReadFull(body, extra[:])
			if count != 0 {
				return 0, ErrLimit
			}
			if e != io.EOF {
				return 0, e
			}
		}
		return n, err
	}()
	if err != nil {
		return p.Upload, err
	}
	if length >= 0 && n != length {
		return p.Upload, io.ErrUnexpectedEOF
	}
	if n == 0 {
		return p.Upload, nil
	}
	if err = r.Files.SyncFile(f); err != nil {
		return p.Upload, err
	}
	rec := p.record
	rec.Offset += n
	rec.Expires = r.uploads.now().Add(r.uploads.Lifetime).UTC()
	err = r.save(rec)
	if err == nil || errors.Is(err, ErrUncertain) {
		p.record = rec
		p.needsSync = err != nil
	}
	return p.Upload, err
}

func (r *Root) CommitUpload(id string) (Node, error) {
	p, err := r.acquire(id)
	if err != nil {
		return Node{}, err
	}
	defer p.mu.Unlock()
	if p.Offset != p.Size {
		return Node{}, ErrConflict
	}
	name := dataName(id)
	f, err := r.Files.ReopenUpload(name)
	if errors.Is(err, os.ErrNotExist) {
		// A previous rename may have succeeded while verification was unavailable.
		r.uploads.forget(p)
		_ = r.Service().discard(id)
		return Node{}, ErrUncertain
	}
	if err != nil {
		return Node{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Node{}, err
	}
	if st.Size() != p.Size {
		return Node{}, ErrDamaged
	}
	if err = r.chown(f, p.CreatorUID, p.CreatorGID); err != nil {
		return Node{}, err
	}
	n, attempted, err := r.publish(name, string(p.Path), f, p.Options)
	if err != nil {
		if !attempted {
			// Preparation may already have changed the private mode. A second
			// path lookup can fail for the same reason as preparation.
			return Node{}, errors.Join(err, f.Chmod(0600))
		}
		current, check := r.Files.Stat(name)
		if errors.Is(check, os.ErrNotExist) {
			r.uploads.forget(p)
			_ = r.Service().discard(id)
			return Node{}, ErrUncertain
		}
		if check != nil {
			// Keep the reservation until we can verify the private path.
			// The open descriptor may already refer to the public file.
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return Node{}, ErrUncertain
			}
			return Node{}, err
		}
		if !os.SameFile(st, current) {
			r.uploads.forget(p)
			r.uploads.isolate(id, ErrDamaged)
			return Node{}, ErrUncertain
		}
		_, _, _, _, links := r.Files.Identity(current)
		if links != 1 {
			r.uploads.forget(p)
			r.uploads.isolate(id, ErrDamaged)
			return Node{}, ErrUncertain
		}
		// The worker has exited or replied. The original, singly linked inode
		// still in staging proves that this attempt did not publish it.
		if errors.Is(err, ErrUncertain) {
			err = ErrBusy
		}
		// A failed rename may have followed chmod/chown. Keep retries accessible.
		if e := f.Chmod(0600); e != nil {
			return Node{}, errors.Join(err, e)
		}
		return Node{}, err
	}
	r.uploads.forget(p)
	_ = r.Service().discard(id) // Publication and both directory syncs succeeded.
	return n, nil
}

func (r *Root) AbortUpload(id string) error {
	p, err := r.acquire(id)
	if err != nil {
		return err
	}
	defer p.mu.Unlock()
	r.uploads.forget(p)
	if err = r.Service().discard(id); err != nil {
		return ErrUncertain
	}
	return nil
}

// Only work already detached from the active map may be retried.
func (r *Root) discard(id string) error {
	err := removeUpload(r.Files, uploadDir(id))
	u := r.uploads
	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil {
		u.cleanup[id] = true
	} else {
		delete(u.cleanup, id)
	}
	return err
}

func (r *Root) Cleanup() error {
	u := r.uploads
	if u == nil {
		return nil
	}
	u.mu.Lock()
	list := make([]*pending, 0, len(u.active))
	for _, p := range u.active {
		list = append(list, p)
	}
	retry := make([]string, 0, len(u.cleanup))
	for id, ready := range u.cleanup {
		if ready {
			retry = append(retry, id)
			u.cleanup[id] = false
		}
	}
	u.mu.Unlock()
	var result error
	for _, id := range retry {
		if err := r.discard(id); err != nil {
			result = err
		}
	}
	for _, p := range list {
		if !p.mu.TryLock() {
			continue
		}
		if !p.removed && !p.Expires.After(r.uploads.now()) {
			if err := removeUpload(r.Files, uploadDir(p.ID)); err != nil {
				// Keep its reservation until cleanup succeeds. Active IDs retry here.
				u.mu.Lock()
				u.cleanup[p.ID] = false
				u.mu.Unlock()
				result = err
			} else {
				u.forget(p)
			}
		}
		p.mu.Unlock()
	}
	return result
}
