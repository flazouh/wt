package gitwt

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// du counts a clone as a full copy, so only the address of the first block on
// disk shows whether two files share it.
func firstBlock(t *testing.T, path string) int64 {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	addr, err := physical(file)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestATakenWorktreeSharesItsBlocksWithTheMainCheckout(t *testing.T) {
	f := newFixture(t)
	path := f.take("feature/shared", "main")
	for _, rel := range []string{"src/a.go", "src/deep/b.go", "bin/run"} {
		a, b := firstBlock(t, filepath.Join(f.dir, rel)), firstBlock(t, filepath.Join(path, rel))
		if a != b {
			t.Errorf("%s: blocks %d and %d, want one", rel, a, b)
		}
	}
}

func TestAnImmutableFileIsWrittenByGit(t *testing.T) {
	f := newFixture(t)
	want := f.plain("main")
	src := filepath.Join(f.dir, "src/a.go")
	if err := unix.Chflags(src, unix.UF_IMMUTABLE); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = unix.Chflags(src, 0) })
	path := f.take("feature/flag", "main")
	f.same(want, path)
	if err := os.WriteFile(filepath.Join(path, "src/a.go"), []byte("x"), 0o644); err != nil {
		t.Fatalf("the clone kept the immutable flag: %v", err)
	}
}
