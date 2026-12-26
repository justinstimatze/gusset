package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveListPrune(t *testing.T) {
	d := Open(t.TempDir(), "/profile")
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	const ext = "{1234}/..@x"
	now := time.Unix(1_800_000_000, 0)
	for i := range Keep + 3 {
		if err := os.WriteFile(filepath.Join(src, "files", "1"), fmt.Append(nil, i), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Save(ext, src, now); err != nil { // all in the same millisecond
			t.Fatal(err)
		}
	}
	if err := d.Prune(ext); err != nil {
		t.Fatal(err)
	}
	got, err := d.List(ext)
	if err != nil || len(got) != Keep {
		t.Fatalf("kept %d (%v), want %d", len(got), err, Keep)
	}
	b, err := os.ReadFile(filepath.Join(got[0].Path, "files", "1"))
	if err != nil || string(b) != fmt.Sprint(Keep+2) {
		t.Fatalf("newest backup holds %q (%v)", b, err)
	}
	if ids, _ := d.Extensions(); len(ids) != 1 || ids[0] != ext {
		t.Fatalf("extensions = %v", ids)
	}
}

func TestBadExtensionID(t *testing.T) {
	d := Open(t.TempDir(), "/profile")
	for _, id := range []string{"", ".", ".."} {
		if _, err := d.Save(id, t.TempDir(), time.Now()); err == nil {
			t.Errorf("Save(%q) succeeded", id)
		}
	}
}
