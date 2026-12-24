package filesystem

import (
	"os"
	"strings"
	"testing"
)

func TestDirectoryBatchRetainsOneDescriptorPerDepth(t *testing.T) {
	root, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	view, finish := root.BatchDirectorySync()
	f := view.(*Files)
	for _, p := range []string{"a", "b", "a/c", "a/d", "b/e", "b/f"} {
		if err = f.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"a/c", "a/d", "b/e", "b/f", "a", "b"} {
		if err = f.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.dirty) != 2 {
		t.Fatal(len(f.dirty))
	}
	if err = finish(); err != nil || len(f.dirty) != 0 {
		t.Fatal(err)
	}
	if _, err = os.Stat(root.root.Name()); err != nil {
		t.Fatal(err)
	}
}

func TestDescriptorLabelsDoNotExposePaths(t *testing.T) {
	f, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	stage := t.TempDir()
	if err = os.Chmod(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err = f.AttachStage(stage); err != nil {
		t.Fatal(err)
	}
	if err = f.Mkdir("sensitive", 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sensitive/staging-entry", ".filegate/sensitive"} {
		parent, _, err := f.parent(name)
		if err != nil {
			t.Fatal(err)
		}
		parent.Close()
		if strings.Contains(parent.Name(), "sensitive") {
			t.Fatal("parent path exposed")
		}
		for _, flags := range []int{os.O_CREATE | os.O_RDWR, os.O_RDONLY} {
			file, err := f.Open(name, flags, 0600)
			if err != nil {
				t.Fatal(err)
			}
			file.Close()
			if strings.Contains(file.Name(), "sensitive") || privateFile(file) != privatePath(name) {
				t.Fatal("incorrect descriptor label", file.Name())
			}
		}
	}
}
