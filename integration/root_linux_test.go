//go:build linux

package integration_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k2b-dev/filegate/v8/domain"
	"github.com/k2b-dev/filegate/v8/infra/filesystem"
)

var ctx = context.Background()

type fixture struct {
	r     *domain.Root
	data  string
	stage string
	files domain.Files
}

func setup(t testing.TB) *fixture {
	t.Helper()
	base := t.TempDir()
	data := filepath.Join(base, "data")
	if e := os.Mkdir(data, 0700); e != nil {
		t.Fatal(e)
	}
	f, e := filesystem.Open(data)
	if e != nil {
		t.Fatal(e)
	}
	work := filepath.Join(base, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if e = f.AttachStage(work); e != nil {
		t.Fatal(e)
	}
	r := &domain.Root{Files: f, Config: domain.RootConfig{Path: data, MaxEntries: 100000, MaxDepth: 100, MaxCopyBytes: 1 << 30}, MaxBytes: 1 << 33}
	if e = r.Start(domain.UploadLimits{Count: 32, Bytes: 1 << 34, Lifetime: time.Hour}, func() time.Time { return time.Unix(1700000000, 0) }); e != nil {
		t.Fatal(e)
	}
	return &fixture{r, data, filepath.Join(work, "filegate-v8"), f}
}

func put(t *testing.T, r *domain.Root, p, bytes string, o domain.WriteOptions) domain.Node {
	t.Helper()
	n, e := r.Put(ctx, p, strings.NewReader(bytes), o)
	if e != nil {
		t.Fatal(e)
	}
	return n
}

func read(t *testing.T, r *domain.Root, p string) string {
	t.Helper()
	f, e := r.Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	b, e := io.ReadAll(f)
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}
