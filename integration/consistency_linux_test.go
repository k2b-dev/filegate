//go:build linux

package integration_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k2b-dev/filegate/v8/domain"
	"github.com/k2b-dev/filegate/v8/infra/filesystem"
)

func TestLiveRenameDuringEnumeration(t *testing.T) {
	for _, op := range []string{"scan", "copy", "moved-only", "move"} {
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
				if op == "moved-only" {
					return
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
			case "copy", "moved-only":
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
				if !errors.As(err, &partial) || partial.Completed != 2 || !errors.Is(err, domain.ErrConflict) {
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

func TestExecutionMoveUsesActorLookup(t *testing.T) {
	x := executionFixture(t)
	if err := os.MkdirAll(filepath.Join(x.data, "closed/exists"), 0700); err != nil {
		t.Fatal(err)
	}
	r := executionView(t, x)
	put(t, r, "file", "ok", domain.WriteOptions{})
	for _, dir := range []string{"exists", "missing"} {
		if _, err := r.Move("file", "closed/"+dir+"/target"); !errors.Is(err, os.ErrPermission) {
			t.Fatal(dir, err)
		}
	}
}

type vanishOnCheck struct {
	domain.Files
	root, path string
	count      int
}

func (v *vanishOnCheck) Stat(path string) (os.FileInfo, error) {
	if path == v.path {
		v.count--
		if v.count == 0 {
			if err := os.Remove(filepath.Join(v.root, path)); err != nil {
				return nil, err
			}
		}
	}
	return v.Files.Stat(path)
}
func TestVanishingSearchSubtreeAndDeleteChild(t *testing.T) {
	x := setup(t)
	if err := os.Mkdir(filepath.Join(x.data, "gone"), 0755); err != nil {
		t.Fatal(err)
	}
	put(t, x.r, "report", "ok", domain.WriteOptions{})
	x.r.Files = &vanishOnCheck{x.files, x.data, "gone", 1}
	page, e := x.r.List(ctx, ".", "report", domain.ListingOptions{Limit: 10}, 5)
	if e != nil || len(page.Items) != 1 || !page.Incomplete || page.Reason != "changed" || page.Skipped != 1 {
		t.Fatal(page, e)
	}
	if err := os.Mkdir(filepath.Join(x.data, "dir"), 0755); err != nil {
		t.Fatal(err)
	}
	put(t, x.r, "dir/file", "ok", domain.WriteOptions{})
	x.r.Files = &vanishOnCheck{x.files, x.data, "dir/file", 1}
	if e = x.r.Remove(ctx, "dir", true); e != nil {
		t.Fatal(e)
	}
}

type ignoredChmod struct{ domain.Files }

func (ignoredChmod) Chmod(*os.File, os.FileMode) error { return nil }
func TestPrivateVerificationIsNotAnUncertainMutation(t *testing.T) {
	x := setup(t)
	x.r.Files = ignoredChmod{x.files}
	_, err := x.r.Mkdir("group", domain.DirectoryOptions{Ownership: &domain.Ownership{DirMode: "2770"}})
	if !errors.Is(err, os.ErrPermission) || errors.Is(err, domain.ErrUncertain) {
		t.Fatal(err)
	}
	if _, err = x.r.Stat("group"); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

type swapOnOpen struct {
	domain.Files
	at   string
	swap func()
}

func (f *swapOnOpen) Open(p string, flags int, m os.FileMode) (*os.File, error) {
	if f.at == p {
		f.at = ""
		f.swap()
	}
	return f.Files.Open(p, flags, m)
}

func TestReplacedSearchDirectory(t *testing.T) {
	for _, at := range []string{"dir", "dir/nested"} {
		for _, kind := range []string{"file", "symlink"} {
			t.Run(at+"/"+kind, func(t *testing.T) {
				x := setup(t)
				put(t, x.r, "report", "ok", domain.WriteOptions{})
				dir := filepath.Join(x.data, "dir")
				if e := os.MkdirAll(dir+"/nested", 0755); e != nil {
					t.Fatal(e)
				}
				x.r.Files = &swapOnOpen{x.files, at, func() {
					if e := os.Rename(dir, dir+"-old"); e != nil {
						t.Fatal(e)
					}
					if kind == "file" {
						put(t, x.r, "dir", "replacement", domain.WriteOptions{})
					} else if e := os.Symlink("dir-old", dir); e != nil {
						t.Fatal(e)
					}
				}}
				page, e := x.r.List(ctx, ".", "report", domain.ListingOptions{Limit: 10}, 5)
				if e != nil || len(page.Items) != 1 || !page.Incomplete || page.Reason != "changed" || page.Skipped == 0 {
					t.Fatal(page, e)
				}
			})
		}
	}
}

type replacePublishedDir struct {
	domain.Files
	after string
}

func (f replacePublishedDir) Rename(a, b string, replace bool) error {
	if err := f.Files.Rename(a, b, replace); err != nil {
		return err
	}
	if b == f.after {
		if err := f.Files.Rename("dest", "dest-old", false); err != nil {
			return err
		}
		return f.Files.Mkdir("dest", 0755)
	}
	return nil
}

func TestCopyDetectsDestinationReplacement(t *testing.T) {
	for _, after := range []string{"dest", "dest/child", "dest/child/last"} {
		t.Run(after, func(t *testing.T) {
			x := setup(t)
			if e := os.MkdirAll(filepath.Join(x.data, "src/child"), 0755); e != nil {
				t.Fatal(e)
			}
			put(t, x.r, "src/child/last", "data", domain.WriteOptions{})
			x.r.Files = replacePublishedDir{x.files, after}
			_, err := x.r.Copy(ctx, "src", "dest", true)
			var partial *domain.PartialError
			if !errors.As(err, &partial) || partial.Completed != 1+strings.Count(after, "/") || !errors.Is(err, domain.ErrConflict) {
				t.Fatal(err, partial)
			}
			if files, e := os.ReadDir(filepath.Join(x.data, "dest")); e != nil || len(files) != 0 {
				t.Fatal(files, e)
			}
		})
	}
}

type swapDuringRemove struct {
	domain.Files
	at   string
	swap func()
}

func (f *swapDuringRemove) StatChild(d *os.File, name string) (os.FileInfo, error) {
	if f.at == "subtree" && name == "sub" {
		f.swap()
	}
	return f.Files.StatChild(d, name)
}
func (f *swapDuringRemove) RemoveObserved(name string, parent, entry os.FileInfo) error {
	if f.at != "subtree" && name == "tree/sub/file" {
		f.swap()
	}
	return f.Files.RemoveObserved(name, parent, entry)
}

func TestRemoveDoesNotAdoptReplacement(t *testing.T)          { checkRemoveReplacement(t, false) }
func TestExecutionRemoveDoesNotAdoptReplacement(t *testing.T) { checkRemoveReplacement(t, true) }
func checkRemoveReplacement(t *testing.T, execution bool) {
	for _, at := range []string{"subtree", "parent", "leaf"} {
		t.Run(at, func(t *testing.T) {
			var x *fixture
			var r *domain.Root
			if execution {
				x = executionFixture(t)
				r = executionView(t, x)
			} else {
				x = setup(t)
				r = x.r
			}
			for _, name := range []string{"tree", "tree/sub", "replacement", "replacement/sub"} {
				if _, err := r.Mkdir(name, domain.DirectoryOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			put(t, r, "tree/sub/file", "original", domain.WriteOptions{})
			put(t, r, "replacement/sub/file", "other", domain.WriteOptions{})
			r.Files = &swapDuringRemove{r.Files, at, func() {
				suffix := map[string]string{"subtree": "", "parent": "/sub", "leaf": "/sub/file"}[at]
				if err := os.Rename(x.data+"/tree"+suffix, x.data+"/saved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(x.data+"/replacement"+suffix, x.data+"/tree"+suffix); err != nil {
					t.Fatal(err)
				}
			}}
			if err := r.Remove(ctx, "tree", true); !errors.Is(err, domain.ErrConflict) {
				t.Fatal(err)
			}
			if got := read(t, r, "tree/sub/file"); got != "other" {
				t.Fatal(got)
			}
		})
	}
}

type brokenFlush struct{ domain.Files }

func (b brokenFlush) BatchDirectorySync() (domain.Files, func() error) {
	return b.Files, func() error { return errors.New("failed flush") }
}
func TestRecursiveLimitsAndFinalFlush(t *testing.T) {
	x := setup(t)
	if err := os.MkdirAll(x.data+"/src/sub", 0755); err != nil {
		t.Fatal(err)
	}
	put(t, x.r, "src/sub/file", "content", domain.WriteOptions{})
	x.r.Config.MaxEntries = 2
	x.r.Config.MaxDepth = 2
	if _, err := x.r.Copy(ctx, "src", "dst", true); err != nil {
		t.Fatal(err)
	}
	if err := x.r.Remove(ctx, "dst", true); err != nil {
		t.Fatal(err)
	}
	x.r.Files = brokenFlush{x.files}
	_, copyErr := x.r.Copy(ctx, "src", "dst", true)
	for _, err := range []error{copyErr, x.r.Remove(ctx, "dst", true)} {
		var partial *domain.PartialError
		if !errors.As(err, &partial) || partial.Completed != 3 || !errors.Is(err, domain.ErrUncertain) {
			t.Fatal(err, partial)
		}
	}
}

func TestCopyTypeChanges(t *testing.T) {
	for _, at := range []string{"src/file", "dst", "original-symlink"} {
		t.Run(at, func(t *testing.T) {
			x := setup(t)
			if err := os.Mkdir(x.data+"/src", 0755); err != nil {
				t.Fatal(err)
			}
			want := domain.ErrConflict
			if at == "original-symlink" {
				if err := os.Symlink(".", x.data+"/src/file"); err != nil {
					t.Fatal(err)
				}
				want = domain.ErrInvalid
			} else {
				put(t, x.r, "src/file", "content", domain.WriteOptions{})
				x.r.Files = &swapOnOpen{x.files, at, func() {
					p := filepath.Join(x.data, at)
					if e := os.Rename(p, x.data+"/saved"); e != nil {
						t.Fatal(e)
					}
					if at == "dst" {
						if e := os.WriteFile(p, nil, 0644); e != nil {
							t.Fatal(e)
						}
					} else if e := os.Mkdir(p, 0755); e != nil {
						t.Fatal(e)
					}
				}}
			}
			_, err := x.r.Copy(ctx, "src", "dst", true)
			var partial *domain.PartialError
			if !errors.Is(err, want) || !errors.As(err, &partial) || partial.Completed != 1 {
				t.Fatal(err, partial)
			}
		})
	}
}
