//go:build linux

package integration_test

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k2b-dev/filegate/v8/domain"
	"github.com/k2b-dev/filegate/v8/infra/filesystem"
)

func TestFreshReadOnlyTree(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "data")
	legacy := filepath.Join(data, ".filegate")
	if e := os.MkdirAll(legacy, 0700); e != nil {
		t.Fatal(e)
	}
	old := []string{legacy + "/version", base + "/pebble"}
	for _, file := range old {
		if e := os.WriteFile(file, []byte("untouched"), 0400); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.Chmod(data, 0555); e != nil {
		t.Fatal(e)
	}
	defer os.Chmod(data, 0700)
	files, e := filesystem.Open(data)
	if e != nil {
		t.Fatal(e)
	}
	defer files.Close()
	r := &domain.Root{Files: files, Config: domain.RootConfig{Path: data, ReadOnly: true, MaxEntries: 10, MaxDepth: 2}}
	if e = r.Start(domain.UploadLimits{}, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = r.Put(ctx, "new", strings.NewReader("x"), domain.WriteOptions{}); !errors.Is(e, domain.ErrDisabled) {
		t.Fatal(e)
	}
	if children, e := os.ReadDir(data); e != nil || len(children) != 1 {
		t.Fatal(children, e)
	}
	if e = os.Chmod(data, 0755); e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command("sh", "-ec", "printf 'external' > new && mv new final")
	cmd.Dir = data
	if e = cmd.Run(); e != nil {
		t.Fatal(e)
	}
	if read(t, r, "final") != "external" {
		t.Fatal("stale")
	}
	if _, e = r.Open(".filegate/version"); e == nil {
		t.Fatal("legacy files exposed")
	}
	for _, file := range old {
		b, e := os.ReadFile(file)
		if e != nil || string(b) != "untouched" {
			t.Fatal(e)
		}
	}
}

func TestScanBoundsAndPartialOperations(t *testing.T) {
	x := setup(t)
	if _, e := x.r.Mkdir("d", domain.DirectoryOptions{}); e != nil {
		t.Fatal(e)
	}
	for _, s := range []string{"z", "a", "bb"} {
		put(t, x.r, "d/"+s, s, domain.WriteOptions{})
	}
	page, e := x.r.List(ctx, "d", "", domain.ListingOptions{Sort: "size", Order: "desc", Limit: 1}, 3)
	if e != nil || len(page.Items) != 1 || page.Items[0].Path != "d/bb" || page.Next == nil {
		t.Fatal(page, e)
	}
	if _, e = x.r.List(ctx, ".", "b", domain.ListingOptions{Limit: 1}, 1); e != nil {
		t.Fatal(e)
	}
	if _, e = x.r.List(ctx, "d", "", domain.ListingOptions{Limit: 1}, 2); !errors.Is(e, domain.ErrLimit) {
		t.Fatal(e)
	}
	if _, e = x.r.Copy(ctx, "d", "d/sub", true); !errors.Is(e, domain.ErrInvalid) {
		t.Fatal(e)
	}
	x.r.Config.MaxEntries = 2
	var partial *domain.PartialError
	if _, e = x.r.Copy(ctx, "d", "other", true); !errors.As(e, &partial) || partial.Completed != 3 {
		t.Fatal(partial, e)
	}
	if e = x.r.Remove(ctx, "d", true); !errors.As(e, &partial) || partial.Completed != 2 {
		t.Fatal(partial, e)
	}
	x.r.Config.MaxEntries = 1
	s := serve(t, x, false)
	count := 0
	e = s.c.Stream(ctx, "other", func(domain.Node) error { count++; return nil })
	if e != nil || count != 2 {
		t.Fatal(count, e)
	}
}

type failedSync struct {
	domain.Files
	err error
}

func (f failedSync) SyncFile(*os.File) error { return f.err }
func TestSyncFailureDoesNotPublishOrAdvance(t *testing.T) {
	x := setup(t)
	u, e := x.r.CreateUpload("out", 3, domain.WriteOptions{})
	if e != nil {
		t.Fatal(e)
	}
	for _, err := range []error{syscall.ENOSPC, syscall.EIO} {
		x.r.Files = failedSync{x.files, err}
		if _, e = x.r.Append(ctx, u.ID, 0, 3, strings.NewReader("abc")); !errors.Is(e, err) {
			t.Fatal(e)
		}
		if current, e := x.r.Upload(u.ID); e != nil || current.Offset != 0 {
			t.Fatal(current, e)
		}
		if _, e = x.r.Put(ctx, "out", strings.NewReader("abc"), domain.WriteOptions{}); !errors.Is(e, err) {
			t.Fatal(e)
		}
		if _, e = x.r.Stat("out"); !os.IsNotExist(e) {
			t.Fatal(e)
		}
	}
	x.r.Files = x.files
	if _, e = x.r.Append(ctx, u.ID, 0, 3, strings.NewReader("xyz")); e != nil {
		t.Fatal(e)
	}
	if _, e = x.r.CommitUpload(u.ID); e != nil || read(t, x.r, "out") != "xyz" {
		t.Fatal(e)
	}
}

func TestAppendBusyAndCleanup(t *testing.T) {
	x := setup(t)
	now := time.Unix(1700000000, 0)
	r := &domain.Root{Files: x.files, Config: x.r.Config, MaxBytes: 10}
	if e := r.Start(domain.UploadLimits{Count: 1, Bytes: 3, Lifetime: time.Hour}, func() time.Time { return now }); e != nil {
		t.Fatal(e)
	}
	u, e := r.CreateUpload("out", 3, domain.WriteOptions{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.CreateUpload("other", 1, domain.WriteOptions{}); !errors.Is(e, domain.ErrUploadCapacity) {
		t.Fatal(e)
	}
	f := publishFiles{Files: x.files, block: make(chan struct{}), proceed: make(chan struct{})}
	r.Files = f
	done := make(chan error, 1)
	go func() { _, e := r.Append(ctx, u.ID, 0, 3, strings.NewReader("abc")); done <- e }()
	<-f.block
	now = now.Add(2 * time.Hour)
	if e = r.Cleanup(); e != nil {
		t.Error(e)
	}
	if _, e = r.Append(ctx, u.ID, 0, 3, strings.NewReader("bad")); !errors.Is(e, domain.ErrBusy) {
		t.Error(e)
	}
	close(f.proceed)
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if current, e := r.Upload(u.ID); e != nil || current.Offset != 3 || !current.Expires.Equal(now.Add(time.Hour)) {
		t.Fatal(current, e)
	}
	now = now.Add(2 * time.Hour)
	if e = r.Cleanup(); e != nil {
		t.Fatal(e)
	}
	if _, e = r.Upload(u.ID); !os.IsNotExist(e) {
		t.Fatal(e)
	}
}

func BenchmarkLive(b *testing.B) {
	for _, count := range []int{128, 8192} {
		x := setup(b)
		for i := 0; i < count; i++ {
			if e := os.WriteFile(fmt.Sprintf("%s/%08d", x.data, i), nil, 0600); e != nil {
				b.Fatal(e)
			}
		}
		for _, first := range []bool{true, false} {
			b.Run(fmt.Sprintf("entries=%d/first=%t", count, first), func(b *testing.B) {
				b.ReportAllocs()
				visit := func(string, domain.Node) error {
					if first {
						return io.EOF
					}
					return nil
				}
				for b.Loop() {
					err := x.r.Scan(ctx, ".", false, visit)
					if first && err != io.EOF || !first && err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
	for _, size := range []int64{64 << 10, 64 << 20} {
		x := setup(b)
		f, e := os.Create(x.data + "/source")
		if e != nil {
			b.Fatal(e)
		}
		if e = f.Truncate(size); e != nil {
			b.Fatal(e)
		}
		f.Close()
		b.Run(fmt.Sprintf("stream=%d", size), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(size)
			for b.Loop() {
				file, e := x.r.Open("source")
				if e != nil {
					b.Fatal(e)
				}
				n, e := io.Copy(io.Discard, file)
				file.Close()
				if e != nil || n != size {
					b.Fatal(n, e)
				}
			}
		})
	}
}

func TestConcurrentCreatorAndSpecialEntries(t *testing.T) {
	x := setup(t)
	x.r.Files = &directoryFiles{Files: x.files, beforeRename: func(_, target string) error {
		cmd := exec.Command("sh", "-ec", "printf other > tmp && mv tmp out")
		cmd.Dir = x.data
		return cmd.Run()
	}}
	if _, e := x.r.Put(ctx, "out", strings.NewReader("ours"), domain.WriteOptions{}); !errors.Is(e, domain.ErrPathConflict) {
		t.Fatal(e)
	}
	if read(t, x.r, "out") != "other" {
		t.Fatal("overwrote concurrent creator")
	}
	x.r.Files = x.files
	if e := syscall.Mkfifo(x.data+"/pipe", 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(".", x.data+"/alias"); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"pipe", "alias/out", "alias"} {
		if f, e := x.r.Open(name); e == nil {
			f.Close()
			t.Fatal("opened", name)
		}
	}
	if n, e := x.r.Stat("pipe"); e != nil || n.Type != "special" {
		t.Fatal(n, e)
	}
	if _, e := x.r.Mkdir("personal", domain.DirectoryOptions{Ownership: &domain.Ownership{DirMode: "0700"}}); e != nil {
		t.Fatal(e)
	}
	assertKernelRights(t, x, "personal", 0700, os.Geteuid(), os.Getegid())
}

func TestRestartLeavesForeignFilesAndDisabledUploads(t *testing.T) {
	x := setup(t)
	u := staged(t, x.r, "new")
	other := filepath.Join(x.stage, "421ad28e-baba-4292-a323-e793a5aae099")
	if e := os.WriteFile(other, []byte("foreign"), 0600); e != nil {
		t.Fatal(e)
	}
	fresh := &domain.Root{Files: x.files, Config: x.r.Config, MaxBytes: x.r.MaxBytes}
	if e := fresh.Start(domain.UploadLimits{}, nil); e != nil {
		t.Fatal(e)
	}
	if _, e := fresh.Upload(u.ID); !errors.Is(e, domain.ErrDisabled) {
		t.Fatal(e)
	}
	put(t, fresh, "direct", "plain", domain.WriteOptions{})
	if e := restart(t, x, 1700000001); e != nil {
		t.Fatal(e)
	}
	if b, e := os.ReadFile(other); e != nil || string(b) != "foreign" {
		t.Fatal(e)
	}
	if _, e := x.r.CommitUpload(u.ID); e != nil {
		t.Fatal(e)
	}
}

func TestExecutionRawNameAndCommitRace(t *testing.T) {
	x := executionFixture(t)
	r := executionView(t, x)
	other := executionView(t, x)
	u := staged(t, r, "name\xff")
	start := make(chan struct{})
	result := make(chan error, 2)
	for _, view := range []*domain.Root{r, other} {
		go func() { <-start; _, e := view.CommitUpload(u.ID); result <- e }()
	}
	close(start)
	successes := 0
	for range 2 {
		e := <-result
		if e == nil {
			successes++
		} else if !errors.Is(e, domain.ErrBusy) && !errors.Is(e, os.ErrNotExist) {
			t.Fatal(e)
		}
	}
	if successes != 1 || read(t, r, "name\xff") != "abc" {
		t.Fatal(successes)
	}
	assertKernelRights(t, x, "name\xff", 0644, int(executionUID), int(executionGID))
}
