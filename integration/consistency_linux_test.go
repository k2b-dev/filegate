//go:build linux

package integration_test

import (
	"errors"
	"github.com/k2b-dev/filegate/v8/domain"
	"github.com/k2b-dev/filegate/v8/infra/filesystem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLiveRenameDuringEnumeration(t *testing.T) {
	for _, op := range []string{"scan", "copy", "move"} {
		t.Run(op, func(t *testing.T) {
			x := setup(t)
			src := filepath.Join(x.data, "src")
			if err := os.Mkdir(src, 0755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"one", "two", "three"} {
				put(t, x.r, "src/"+name, name, domain.WriteOptions{})
			}
			replace := func() {
				if err := os.Rename(src, src+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(src, 0755); err != nil {
					t.Fatal(err)
				}
			}
			switch op {
			case "scan":
				seen := 0
				err := x.r.Scan(ctx, "src", false, func(_ string, _ domain.Node) error {
					seen++
					if seen == 1 {
						replace()
					}
					return nil
				})
				if !errors.Is(err, domain.ErrConflict) {
					t.Fatal(err)
				}
			case "copy":
				moved := false
				x.r.Files = &directoryFiles{Files: x.files, beforeRename: func(_, b string) error {
					if !moved && strings.HasPrefix(b, "dest/") {
						replace()
						moved = true
					}
					return nil
				}}
				_, err := x.r.Copy(ctx, "src", "dest", true)
				var partial *domain.PartialError
				if !errors.As(err, &partial) || partial.Completed != 2 {
					t.Fatal(err, partial)
				}
			case "move":
				x.r.Files = consumeMove{x.files}
				if _, err := x.r.Move("src", "dest"); !errors.Is(err, domain.ErrUncertain) {
					t.Fatal(err)
				}
			}
		})
	}
}

type consumeMove struct{ domain.Files }

func (f consumeMove) Rename(a, b string, replace bool) error {
	if err := f.Files.Rename(a, b, replace); err != nil {
		return err
	}
	return f.Files.Rename(b, b+"-processed", false)
}

func TestSearchAndReservedCopy(t *testing.T) {
	x := setup(t)
	if err := os.Mkdir(filepath.Join(x.data, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".fg-note", "report1", "report2"} {
		if err := os.WriteFile(filepath.Join(x.data, "src", name), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	page, err := x.r.List(ctx, "src", "report", domain.ListingOptions{Limit: 2}, 1)
	if err != nil || !page.Incomplete || page.Reason != "limit" || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	if _, err = x.r.Copy(ctx, "src", "copy", true); !errors.Is(err, domain.ErrConflict) {
		t.Fatal(err)
	}
	if err = x.r.Remove(ctx, "src", true); !errors.Is(err, domain.ErrConflict) {
		t.Fatal(err)
	}
}

func TestStrictModesAndTraversal(t *testing.T) {
	x := setup(t)
	o := &domain.Ownership{Mode: "0700"}
	if _, err := x.r.Mkdir("dir", domain.DirectoryOptions{Ownership: o}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := x.r.Mkdir("dir", domain.DirectoryOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.r.SetOwnership("dir", o); !errors.Is(err, domain.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := x.r.Mkdir("dir/sub", domain.DirectoryOptions{}); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(x.data, "dir")
	if err := os.Chmod(d, 0311); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(d, 0700)
	put(t, x.r, "dir/sub/new", "ok", domain.WriteOptions{})
	if read(t, x.r, "dir/sub/new") != "ok" {
		t.Fatal("read")
	}
	f, err := filesystem.Open(x.data)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	private := filepath.Dir(x.stage)
	if err = os.Chmod(private, os.ModeSetgid|0700); err != nil {
		t.Fatal(err)
	}
	if err = f.CheckStage(private); err == nil {
		t.Fatal("accepted setgid staging")
	}
}

func TestExecutionGroupAndSearch(t *testing.T) {
	x := executionFixture(t)
	uid, gid := int(executionUID), int(executionGroup)
	if _, err := x.r.Mkdir("team", domain.DirectoryOptions{Ownership: &domain.Ownership{UID: &uid, GID: &gid, DirMode: "2770"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.r.Mkdir("closed", domain.DirectoryOptions{Ownership: &domain.Ownership{DirMode: "0700"}}); err != nil {
		t.Fatal(err)
	}
	r := executionView(t, x)
	if _, err := r.SetACL("team", domain.AccessACL, domain.ACLFromMode(0750)); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if n, err := r.Stat("team"); err != nil || n.Mode != "2770" {
		t.Fatal(n, err)
	}
	put(t, r, "team/report", "contents", domain.WriteOptions{})
	page, err := r.List(ctx, ".", "report", domain.ListingOptions{Limit: 2}, 5)
	if err != nil || len(page.Items) != 1 || !page.Incomplete || page.Skipped != 1 {
		t.Fatal(page, err)
	}
	if _, err = r.Move("team/report", "report"); err != nil {
		t.Fatal(err)
	}
	if err = r.Remove(ctx, "report", false); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionRestrictiveMkdirAndBatch(t *testing.T) {
	x := executionFixture(t)
	r := executionView(t, x)
	if _, err := r.Mkdir("locked", domain.DirectoryOptions{Ownership: &domain.Ownership{DirMode: "0555"}}); !errors.Is(err, domain.ErrDirectoryPublish) {
		t.Fatal(err)
	}
	if _, err := x.r.Stat("locked"); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := r.Mkdir("source", domain.DirectoryOptions{}); err != nil {
		t.Fatal(err)
	}
	put(t, r, "source/file", "content", domain.WriteOptions{})
	if _, err := r.Copy(ctx, "source", "target", true); err != nil {
		t.Fatal(err)
	}
	if n, err := r.Stat("target/file"); err != nil || n.UID != executionUID {
		t.Fatal(n, err)
	}
	if err := r.Remove(ctx, "target", true); err != nil {
		t.Fatal(err)
	}
	if _, err := x.r.Mkdir("closed", domain.DirectoryOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Copy(ctx, "source", "closed/denied", true); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
}
