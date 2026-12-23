//go:build linux

package integration_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	if e = restart(t, x, 1700000002); !errors.Is(e, domain.ErrDamaged) {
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
	if _, _, e := x.r.List(ctx, ".", "", domain.ListingOptions{Limit: 2}, 10); e != nil {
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
