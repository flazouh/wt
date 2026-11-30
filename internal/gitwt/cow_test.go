package gitwt

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fixture is a checkout with every kind of entry a checkout treats specially.
type fixture struct {
	g    *Git
	dir  string
	t    *testing.T
	base string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	g, dir := repo(t)
	f := &fixture{g: g, dir: dir, t: t, base: t.TempDir()}
	f.write("src/a.go", strings.Repeat("package a\n", 2000), 0o644)
	f.write("src/deep/b.go", strings.Repeat("package b\n", 2000), 0o644)
	f.write("bin/run", "#!/bin/sh\n"+strings.Repeat("# x\n", 3000), 0o755)
	f.write("win.txt", "one\ntwo\n", 0o644)
	f.write(".gitattributes", "win.txt text eol=crlf\nid.txt ident\n", 0o644)
	f.write("id.txt", "$Id$\n", 0o644)
	f.write("empty", "", 0o644)
	f.write("name with\ttab é.txt", strings.Repeat("odd\n", 3000), 0o644)
	if err := os.Symlink("src/a.go", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	f.git("add", "-A")
	f.git("commit", "-qm", "fixture")
	return f
}

func (f *fixture) write(rel, body string, mode fs.FileMode) {
	f.t.Helper()
	p := filepath.Join(f.dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command(f.g.Binary, args...)
	cmd.Dir = f.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// plain is the worktree git itself makes, the reference for every comparison.
func (f *fixture) plain(ref string) string {
	f.t.Helper()
	path := filepath.Join(f.base, "plain")
	f.git("worktree", "add", "-q", "--detach", path, ref)
	f.t.Cleanup(func() { f.git("worktree", "remove", "--force", path) })
	return path
}

func (f *fixture) take(branch, base string) string {
	f.t.Helper()
	path := filepath.Join(f.base, "take", branch)
	if err := f.g.Add(path, branch, base); err != nil {
		f.t.Fatalf("add: %v", err)
	}
	f.t.Cleanup(func() { f.git("worktree", "remove", "--force", path) })
	return path
}

// tree describes every entry under root: type, permissions and content.
func tree(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == ".git" {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		body := ""
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			body, err = os.Readlink(p)
		case info.Mode().IsRegular():
			var raw []byte
			raw, err = os.ReadFile(p)
			body = string(raw)
		}
		fmt.Fprintf(&b, "%q %v %q\n", rel, info.Mode(), body)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func (f *fixture) same(want, got string) {
	f.t.Helper()
	if w, g := tree(f.t, want), tree(f.t, got); w != g {
		f.t.Fatalf("worktree differs from a plain one\nplain:\n%s\ngot:\n%s", w, g)
	}
	cmd := exec.Command(f.g.Binary, "status", "--porcelain")
	cmd.Dir = got
	out, err := cmd.CombinedOutput()
	if err != nil || len(out) != 0 {
		f.t.Fatalf("status is not clean: %v %s", err, out)
	}
}

func TestATakenWorktreeEqualsAPlainOne(t *testing.T) {
	f := newFixture(t)
	f.same(f.plain("main"), f.take("feature/a", "main"))
}

func TestATakenWorktreeOnAnOlderCommitEqualsAPlainOne(t *testing.T) {
	f := newFixture(t)
	f.git("rm", "-q", "src/deep/b.go")
	f.write("src/a.go", "package changed\n", 0o644)
	f.write("src/new.go", "package a\n", 0o644)
	f.write("src/deep", "now a file\n", 0o644)
	f.git("add", "-A")
	f.git("commit", "-qm", "second")
	f.same(f.plain("main~1"), f.take("feature/old", "main~1"))
}

func TestUncommittedWorkInTheMainCheckoutStaysThere(t *testing.T) {
	f := newFixture(t)
	want := f.plain("main")
	f.write("src/a.go", "package edited\n", 0o644)
	f.write("src/deep/b.go", "package staged\n", 0o644)
	f.git("add", "src/deep/b.go")
	f.write("untracked.txt", "private\n", 0o644)
	if err := os.Chmod(filepath.Join(f.dir, "empty"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.same(want, f.take("feature/dirty", "main"))
}

// assume-unchanged makes git report an edited file as clean, so only the hash
// of what was cloned can tell.
func TestAnEditGitWasToldToIgnoreStaysInTheMainCheckout(t *testing.T) {
	f := newFixture(t)
	want := f.plain("main")
	f.git("update-index", "--assume-unchanged", "src/a.go")
	f.write("src/a.go", "package hidden\n", 0o644)
	f.same(want, f.take("feature/hidden", "main"))
}

func TestADirectoryReplacedByASymlinkIsNotFollowed(t *testing.T) {
	f := newFixture(t)
	want := f.plain("main")
	elsewhere := t.TempDir()
	if err := os.Rename(filepath.Join(f.dir, "src", "deep"), filepath.Join(elsewhere, "deep")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "deep"), filepath.Join(f.dir, "src", "deep")); err != nil {
		t.Fatal(err)
	}
	f.same(want, f.take("feature/link", "main"))
}

func TestAnEditInAWorktreeReachesNoOther(t *testing.T) {
	f := newFixture(t)
	one, two := f.take("feature/one", "main"), f.take("feature/two", "main")
	before := tree(t, two)
	if err := os.WriteFile(filepath.Join(one, "src/a.go"), []byte("package one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if tree(t, two) != before {
		t.Fatal("an edit in one worktree changed another")
	}
	if out := f.git("status", "--porcelain"); out != "" {
		t.Fatalf("an edit in a worktree changed the main checkout: %s", out)
	}
}

func TestSparseCheckoutEqualsAPlainOne(t *testing.T) {
	f := newFixture(t)
	f.git("sparse-checkout", "set", "bin")
	f.same(f.plain("main"), f.take("feature/sparse", "main"))
}

func TestASubmoduleEqualsAPlainOne(t *testing.T) {
	f := newFixture(t)
	_, sub := repo(t)
	f.git("-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "vendor/sub")
	f.git("commit", "-qm", "submodule")
	f.same(f.plain("main"), f.take("feature/sub", "main"))
}

// The hook is where a repository refuses or prepares a worktree, so it has to
// run once, after the files are there, with the arguments git gives it.
func TestThePostCheckoutHookRunsAsItDoesForAPlainWorktree(t *testing.T) {
	for name, relative := range map[string]bool{"in .git": false, "in a relative core.hooksPath": true} {
		t.Run(name, func(t *testing.T) { hookParity(t, relative) })
	}
}

func hookParity(t *testing.T, relative bool) {
	// An agent's shell sets this, which hid a hook that was handed one too many.
	t.Setenv("GIT_EDITOR", "")
	os.Unsetenv("GIT_EDITOR")
	f := newFixture(t)
	log := filepath.Join(t.TempDir(), "log")
	hook := fmt.Sprintf("#!/bin/sh\n{ echo \"$*\" $(ls | wc -l); env | sed -n '/^GIT_EXEC_PATH/d;s/^\\(GIT_[A-Z_]*\\)=.*/\\1/p' | sort; } >> %q\n", log)
	if relative {
		f.git("config", "core.hooksPath", "untracked-hooks")
		f.write(".git/info/exclude", "untracked-hooks\n", 0o644)
		f.write("untracked-hooks/post-checkout", hook, 0o755)
	} else {
		f.write(".git/hooks/post-checkout", hook, 0o755)
	}
	f.plain("main")
	want, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(log)
	f.take("feature/hook", "main")
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("hook: got %q, want %q", got, want)
	}
}

func TestAFailingPostCheckoutHookFailsTheTake(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(filepath.Join(f.dir, ".git", "hooks", "post-checkout"), []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.base, "refused")
	if err := f.g.Add(path, "feature/refused", "main"); err == nil {
		t.Fatal("a refusing hook did not fail the take")
	}
}

func TestABranchInUseElsewhereFailsAndLeavesNothing(t *testing.T) {
	f := newFixture(t)
	f.take("feature/busy", "main")
	path := filepath.Join(f.base, "second")
	if err := f.g.Add(path, "feature/busy", "main"); err == nil {
		t.Fatal("a branch checked out elsewhere was handed out twice")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a failed take left %s behind: %v", path, err)
	}
}

// A file saved with CRLF under `text` is clean to git, which normalises it
// before hashing, but a checkout writes LF.
func TestAFileWithOtherLineEndingsIsWrittenByGit(t *testing.T) {
	f := newFixture(t)
	f.write(".gitattributes", "* text\n", 0o644)
	f.git("add", "-A")
	f.git("commit", "-qm", "text")
	want := f.plain("main")
	f.write("src/a.go", strings.Repeat("package a\r\n", 2000), 0o644)
	f.git("add", "-A")
	f.same(want, f.take("feature/crlf", "main"))
}

// A take killed half way leaves an entry git still lists. The pool removes the
// directory and takes the slot again.
func TestAnInterruptedTakeDoesNotBlockTheNextOne(t *testing.T) {
	f := newFixture(t)
	want := f.plain("main")
	path := filepath.Join(f.base, "take", "feature/again")
	f.git("worktree", "add", "-q", "--no-checkout", "-b", "feature/again", path, "main")
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	f.same(want, f.take("feature/again", "main"))
}
