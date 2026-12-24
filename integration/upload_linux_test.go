//go:build linux

package integration_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k2b-dev/filegate/v8/domain"
	"github.com/k2b-dev/filegate/v8/infra/filesystem"
)

func staged(t *testing.T, root *domain.Root, p string) domain.Upload {
	t.Helper()
	u, e := root.CreateUpload(p, 3, domain.WriteOptions{})
	if e != nil {
		t.Fatal(e)
	}
	u, e = root.Append(ctx, u.ID, 0, 3, strings.NewReader("abc"))
	if e != nil {
		t.Fatal(e)
	}
	return u
}

func restart(t *testing.T, x *fixture, now int64) error {
	t.Helper()
	x.files.Close()
	f, e := filesystem.Open(x.data)
	if e != nil {
		return e
	}
	t.Cleanup(func() { f.Close() })
	if e = f.AttachStage(filepath.Dir(x.stage)); e != nil {
		return e
	}
	x.files = f
	x.r = &domain.Root{Files: f, Config: x.r.Config, MaxBytes: x.r.MaxBytes}
	return x.r.Start(domain.UploadLimits{Count: 32, Bytes: 1 << 34, Lifetime: time.Hour}, func() time.Time { return time.Unix(now, 0) })
}

func TestUploadRestart(t *testing.T) {
	x := setup(t)
	u := staged(t, x.r, "a\xff")
	name := filepath.Join(x.stage, "tus-"+u.ID, "data/item")
	if e := os.Chmod(name, 0000); e != nil {
		t.Fatal(e)
	}
	if e := restart(t, x, 1700000001); e != nil {
		t.Fatal(e)
	}
	before, e := os.Stat(name)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = x.r.Append(ctx, u.ID, 3, -1, strings.NewReader("extra")); !errors.Is(e, domain.ErrLimit) {
		t.Fatal(e)
	}
	n, e := x.r.CommitUpload(u.ID)
	if e != nil {
		t.Fatal(e)
	}
	st, e := os.Stat(filepath.Join(x.data, "a\xff"))
	if e != nil || !os.SameFile(before, st) || n.RawPath() != "a\xff" {
		t.Fatal(n, e)
	}
	if read(t, x.r, n.RawPath()) != "abc" {
		t.Fatal("wrong bytes")
	}
	if _, e = x.r.CommitUpload(u.ID); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
}

func TestUploadRecoveryTruncatesOnlyUnconfirmedBytes(t *testing.T) {
	x := setup(t)
	u, e := x.r.CreateUpload("out", 6, domain.WriteOptions{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = x.r.Append(ctx, u.ID, 0, 3, strings.NewReader("abc")); e != nil {
		t.Fatal(e)
	}
	if _, e = x.r.Append(ctx, u.ID, 3, 3, strings.NewReader("xx")); !errors.Is(e, io.ErrUnexpectedEOF) {
		t.Fatal(e)
	}
	if e = restart(t, x, 1700000001); e != nil {
		t.Fatal(e)
	}
	if _, e = x.r.Append(ctx, u.ID, 3, 3, strings.NewReader("def")); e != nil {
		t.Fatal(e)
	}
	if _, e = x.r.CommitUpload(u.ID); e != nil || read(t, x.r, "out") != "abcdef" {
		t.Fatal(e)
	}
	u = staged(t, x.r, "broken")
	if e = os.Truncate(filepath.Join(x.stage, "tus-"+u.ID, "data/item"), 2); e != nil {
		t.Fatal(e)
	}
	if e = restart(t, x, 1700000002); e != nil || x.r.MaintenanceError() == "" {
		t.Fatal(e)
	}
}

type publishFiles struct {
	domain.Files
	block, proceed chan struct{}
	loseReply      bool
}

func (f publishFiles) SyncFile(file *os.File) error {
	if f.block != nil && !fileIsDirectory(file) {
		close(f.block)
		<-f.proceed
	}
	return f.Files.SyncFile(file)
}

func fileIsDirectory(file *os.File) bool { st, e := file.Stat(); return e == nil && st.IsDir() }

func (f publishFiles) Rename(a, b string, replace bool) error {
	if err := f.Files.Rename(a, b, replace); err != nil {
		return err
	}
	if b == "out" && f.loseReply {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func TestUploadCommitIsolation(t *testing.T) {
	x := setup(t)
	u := staged(t, x.r, "out")
	f := publishFiles{x.files, make(chan struct{}), make(chan struct{}), false}
	x.r.Files = f
	done := make(chan error, 1)
	go func() { _, e := x.r.CommitUpload(u.ID); done <- e }()
	<-f.block
	if _, e := x.r.CommitUpload(u.ID); !errors.Is(e, domain.ErrBusy) {
		t.Error(e)
	}
	if e := x.r.AbortUpload(u.ID); !errors.Is(e, domain.ErrBusy) {
		t.Error(e)
	}
	if e := x.r.Cleanup(); e != nil {
		t.Error(e)
	}
	if _, e := x.r.Mkdir("parallel", domain.DirectoryOptions{}); e != nil {
		t.Error(e)
	}
	if _, e := x.r.Stat("parallel"); e != nil {
		t.Error(e)
	}
	if _, e := x.r.List(ctx, ".", "", domain.ListingOptions{Limit: 2}, 10); e != nil {
		t.Error(e)
	}
	close(f.proceed)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
}

func TestUploadUnknownOutcomeDoesNotChangePublicRights(t *testing.T) {
	x := setup(t)
	u := staged(t, x.r, "out")
	x.r.Files = publishFiles{Files: x.files, loseReply: true}
	if _, err := x.r.CommitUpload(u.ID); !errors.Is(err, domain.ErrUncertain) {
		t.Fatal(err)
	}
	assertKernelRights(t, x, "out", 0644, os.Getuid(), os.Getgid())
	if e := restart(t, x, 1700000002); e != nil {
		t.Fatal(e)
	}
	if _, err := x.r.CommitUpload(u.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestExecutionResumableCommit(t *testing.T) {
	x := executionFixture(t)
	r := executionView(t, x)
	u := staged(t, r, "file")
	if _, err := x.r.CommitUpload(u.ID); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if e := os.Chmod(x.data, 0755); e != nil {
		t.Fatal(e)
	}
	_, e := r.CommitUpload(u.ID)
	requireExecutionDenied(t, e)
	if e = restart(t, x, 1700000010); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(x.data, 0777); e != nil {
		t.Fatal(e)
	}
	r = executionView(t, x)
	if _, e = r.CommitUpload(u.ID); e != nil {
		t.Fatal(e)
	}
	assertKernelRights(t, x, "file", 0644, int(executionUID), int(executionGID))
}

func TestExpiredUploadCleanup(t *testing.T) {
	x := setup(t)
	u := staged(t, x.r, "gone")
	if e := restart(t, x, 1700003601); e != nil {
		t.Fatal(e)
	}
	if _, e := x.r.Upload(u.ID); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(x.stage, "tus-"+u.ID)); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
}

type recoverFiles struct {
	domain.Files
	failRemove string
	failSync   bool
}

func (f *recoverFiles) Remove(p string) error {
	if f.failRemove != "" && strings.HasSuffix(p, f.failRemove) {
		return io.ErrUnexpectedEOF
	}
	return f.Files.Remove(p)
}
func (f *recoverFiles) Rename(a, b string, replace bool) error {
	if err := f.Files.Rename(a, b, replace); err != nil {
		return err
	}
	if f.failSync && strings.HasSuffix(b, "/record") {
		return domain.ErrUncertain
	}
	return nil
}
func (f *recoverFiles) Sync(p string) error {
	if f.failSync {
		return domain.ErrUncertain
	}
	return f.Files.Sync(p)
}
func (f *recoverFiles) Identity(st os.FileInfo) (uint64, uint64, uint32, uint32, uint64) {
	d, i, u, g, n := f.Files.Identity(st)
	return d + 1, i, u, g, n
}

func TestUploadRecoveryAccounting(t *testing.T) {
	x := setup(t)
	a := staged(t, x.r, "a")
	b := staged(t, x.r, "b")
	f := &recoverFiles{Files: x.files}
	r := &domain.Root{Files: f, Config: x.r.Config, MaxBytes: x.r.MaxBytes}
	now := func() time.Time { return time.Unix(1700000010, 0) }
	if err := r.Start(domain.UploadLimits{Count: 1, Bytes: 2, Lifetime: time.Hour}, now); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, b.ID} {
		if u, e := r.Upload(id); e != nil || u.Offset != 3 {
			t.Fatal(u, e)
		}
	}
	if _, e := r.CreateUpload("third", 1, domain.WriteOptions{}); !errors.Is(e, domain.ErrUploadCapacity) {
		t.Fatal(e)
	}
	f.failRemove = "/record"
	if n, e := r.CommitUpload(a.ID); e != nil || n.Path != "a" || r.MaintenanceError() == "" {
		t.Fatal(n, e)
	}
	f.failRemove = ""
	if err := r.Cleanup(); err != nil || r.MaintenanceError() != "" {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(x.stage, "tus-"+a.ID)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	r.Config.Path += "-other"
	if err := r.Start(domain.UploadLimits{Count: 1, Bytes: 10, Lifetime: time.Hour}, now); err != nil || r.MaintenanceError() == "" {
		t.Fatal(err)
	}
	if _, err := r.Upload(b.ID); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(x.stage, "tus-"+b.ID, "record")); err != nil {
		t.Fatal(err)
	}
}

func TestUploadDurableOffsetAndAbortRecovery(t *testing.T) {
	for _, part := range []string{"/pending", "/data/item", "/data"} {
		x := setup(t)
		u, err := x.r.CreateUpload("out", 6, domain.WriteOptions{})
		if err != nil {
			t.Fatal(err)
		}
		f := &recoverFiles{Files: x.files, failSync: true}
		x.r.Files = f
		if _, err = x.r.Append(ctx, u.ID, 0, 3, strings.NewReader("abc")); !errors.Is(err, domain.ErrUncertain) {
			t.Fatal(err)
		}
		if _, err = x.r.Upload(u.ID); !errors.Is(err, domain.ErrUncertain) {
			t.Fatal(err)
		}
		f.failSync = false
		if got, e := x.r.Upload(u.ID); e != nil || got.Offset != 3 {
			t.Fatal(got, e)
		}
		f.failRemove = part
		if err = x.r.AbortUpload(u.ID); !errors.Is(err, domain.ErrUncertain) {
			t.Fatal(err)
		}
		if err = restart(t, x, 1700000001); err != nil || x.r.MaintenanceError() != "" {
			t.Fatal(err)
		}
		if _, err = os.Stat(filepath.Join(x.stage, "tus-"+u.ID)); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func TestCommitWorkerLostBeforeRenameKeepsUpload(t *testing.T) {
	x := setup(t)
	u := staged(t, x.r, "out")
	x.r.Files = &directoryFiles{Files: x.files, beforeRename: func(_, target string) error {
		if target == "out" {
			return domain.ErrUncertain
		}
		return nil
	}}
	if _, err := x.r.CommitUpload(u.ID); !errors.Is(err, domain.ErrBusy) {
		t.Fatal(err)
	}
	if current, err := x.r.Upload(u.ID); err != nil || current.Offset != u.Size {
		t.Fatal(current, err)
	}
	if _, err := x.r.Stat("out"); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	x.r.Files = x.files
	if _, err := x.r.CommitUpload(u.ID); err != nil || read(t, x.r, "out") != "abc" {
		t.Fatal(err)
	}
}

func TestCleanupFailureDoesNotMaskCapacity(t *testing.T) {
	x := setup(t)
	now := time.Unix(1700000000, 0)
	if e := x.r.Start(domain.UploadLimits{Count: 2, Bytes: 6, Lifetime: time.Hour}, func() time.Time { return now }); e != nil {
		t.Fatal(e)
	}
	bad := staged(t, x.r, "old")
	staged(t, x.r, "healthy")
	foreign := filepath.Join(x.stage, "tus-"+bad.ID, "foreign")
	if e := os.WriteFile(foreign, []byte("preserve"), 0600); e != nil {
		t.Fatal(e)
	}
	now = now.Add(2 * time.Hour)
	if _, e := x.r.CreateUpload("new", 1, domain.WriteOptions{}); e != nil || x.r.MaintenanceError() == "" {
		t.Fatal(e)
	}
	if _, e := x.r.CreateUpload("other", 1, domain.WriteOptions{}); !errors.Is(e, domain.ErrUploadCapacity) {
		t.Fatal(e)
	}
	if data, e := os.ReadFile(foreign); e != nil || string(data) != "preserve" {
		t.Fatal(e)
	}
}

func TestFailedCreationIsCleanedUp(t *testing.T) {
	x := setup(t)
	f := &recoverFiles{Files: x.files, failSync: true, failRemove: "/record"}
	x.r.Files = f
	if _, e := x.r.CreateUpload("new", 1, domain.WriteOptions{}); e == nil || x.r.MaintenanceError() == "" {
		t.Fatal(e)
	}
	f.failRemove = ""
	if err := x.r.Cleanup(); err != nil || x.r.MaintenanceError() != "" {
		t.Fatal(err)
	}
	if matches, e := filepath.Glob(filepath.Join(x.stage, "tus-*")); e != nil || len(matches) != 0 {
		t.Fatal(matches, e)
	}
}

type statUnavailable struct{ domain.Files }

func (statUnavailable) Stat(string) (os.FileInfo, error) { return nil, syscall.EMFILE }

func TestCommitPreparationFailureKeepsUpload(t *testing.T) {
	x := setup(t)
	u := staged(t, x.r, "out")
	x.r.Files = statUnavailable{x.files}
	_, err := x.r.CommitUpload(u.ID)
	if !errors.Is(err, syscall.EMFILE) || errors.Is(err, domain.ErrUncertain) {
		t.Fatal(err)
	}
	x.r.Files = x.files
	if got, e := x.r.Upload(u.ID); e != nil || got.Offset != 3 || x.r.MaintenanceError() != "" {
		t.Fatal(got, e, x.r.MaintenanceError())
	}
	if _, e := x.r.CommitUpload(u.ID); e != nil || read(t, x.r, "out") != "abc" {
		t.Fatal(e)
	}
}

type failedRenameCheck struct {
	domain.Files
	published bool
}

func (f failedRenameCheck) Rename(a, b string, replace bool) error {
	if !f.published {
		return syscall.EMFILE
	}
	if err := f.Files.Rename(a, b, replace); err != nil {
		return err
	}
	return domain.ErrUncertain
}

func (f failedRenameCheck) Stat(name string) (os.FileInfo, error) {
	if strings.HasSuffix(name, "/data/item") {
		return nil, syscall.EMFILE
	}
	return f.Files.Stat(name)
}

func TestCommitWhenRenameAndVerificationFail(t *testing.T) {
	for _, published := range []bool{false, true} {
		t.Run(map[bool]string{false: "private", true: "published"}[published], func(t *testing.T) {
			x := setup(t)
			u := staged(t, x.r, "out")
			x.r.Files = failedRenameCheck{x.files, published}
			_, err := x.r.CommitUpload(u.ID)
			want := error(syscall.EMFILE)
			if published {
				want = domain.ErrUncertain
			}
			if !errors.Is(err, want) {
				t.Fatal(err)
			}
			x.r.Files = x.files
			if got, e := x.r.Upload(u.ID); e != nil || got.Offset != u.Size || x.r.MaintenanceError() != "" {
				t.Fatal(got, e, x.r.MaintenanceError())
			}
			if published {
				assertKernelRights(t, x, "out", 0644, os.Getuid(), os.Getgid())
				if _, err := x.r.CommitUpload(u.ID); !errors.Is(err, domain.ErrUncertain) {
					t.Fatal(err)
				}
				if _, err := x.r.Upload(u.ID); !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				assertKernelRights(t, x, "out", 0644, os.Getuid(), os.Getgid())
				return
			}
			if err := os.Chmod(filepath.Join(x.stage, "tus-"+u.ID, "data/item"), 0000); err != nil {
				t.Fatal(err)
			}
			if _, err := x.r.CommitUpload(u.ID); err != nil || read(t, x.r, "out") != "abc" {
				t.Fatal(err)
			}
		})
	}
}
