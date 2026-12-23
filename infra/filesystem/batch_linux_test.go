package filesystem

import (
	"os"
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
