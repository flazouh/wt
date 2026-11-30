package gitwt

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// checkOut runs a `git worktree add` with the given arguments, sharing disk
// blocks with the main checkout where the volume can.
//
// Cloning never decides what the worktree holds. Git records the commit in the
// index, hashes every clone, and `reset --hard` writes each file that is missing
// or differs, so a wrong clone costs a write and not a wrong file.
func (g *Git) checkOut(path string, args ...string) error {
	add := []string{"worktree", "add"}
	modes, ok := g.canShare(filepath.Dir(path))
	if !ok {
		_, err := g.run(g.Repo, append(add, args...)...)
		return err
	}
	if _, err := g.run(g.Repo, append(append(add, "--no-checkout"), args...)...); err != nil {
		return err
	}
	if err := g.populate(path, modes); err != nil {
		// Git removes a worktree whose checkout failed. This one was made a
		// moment ago by this call, so nothing in it can be anyone's work.
		_, _ = g.run(g.Repo, "worktree", "remove", "--force", path)
		return err
	}
	return g.postCheckout(path)
}

// postCheckout runs the hook that --no-checkout makes git skip. Not through
// `git hook run`: that exports GIT_DIR, which sends every git command in the
// hook to this worktree, and looks for a relative core.hooksPath inside the new
// worktree, where an ignored hooks directory does not exist yet.
func (g *Git) postCheckout(path string) error {
	hook, err := g.run(g.Repo, "rev-parse", "--git-path", "hooks/post-checkout")
	if err != nil {
		return err
	}
	hook = strings.TrimSuffix(hook, "\n")
	if !filepath.IsAbs(hook) {
		hook = filepath.Join(g.Repo, hook)
	}
	if info, err := os.Stat(hook); err != nil || info.Mode()&0o111 == 0 {
		return nil
	}
	head, err := g.run(path, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	head = strings.TrimSpace(head)
	args := []string{strings.Repeat("0", len(head)), head, "1"}
	run := func(name string, args ...string) error {
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = path, append(os.Environ(), "GIT_EDITOR=:", "GIT_PREFIX=")
		return cmd.Run()
	}
	err = run(hook, args...)
	if errors.Is(err, syscall.ENOEXEC) {
		err = run("/bin/sh", append([]string{hook}, args...)...)
	}
	if err != nil {
		return fmt.Errorf("post-checkout hook: %w", err)
	}
	return nil
}

func (g *Git) populate(path string, modes modes) error {
	if _, err := g.run(path, "read-tree", "HEAD"); err != nil {
		return err
	}
	if files, err := g.shareable(path); err == nil && len(files) > 0 {
		cloneAll(g.Repo, path, files, modes)
		// Exits non-zero when a file needs an update, which is the question
		// being asked and not a failure.
		_, _ = g.run(path, "update-index", "-q", "--really-refresh")
	}
	_, err := g.run(path, "reset", "--hard", "--quiet", "--no-recurse-submodules")
	return err
}

// modes are the permissions a checkout gives a new file under this umask.
type modes struct{ plain, exec fs.FileMode }

func (m modes) allow(info fs.FileInfo, executable bool) bool {
	if executable {
		return info.Mode() == m.exec
	}
	return info.Mode() == m.plain
}

// canShare reports whether a checkout into parent may clone files from the main
// checkout. Every doubt answers no, and then git does all of it.
func (g *Git) canShare(parent string) (modes, bool) {
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
		if os.Getenv(name) != "" {
			return modes{}, false
		}
	}
	// Hooks named in config, git 2.54 and later, are git's to run.
	if out, _ := g.run(g.Repo, "config", "--get-regexp", `^hook\..*\.event$`); out != "" {
		return modes{}, false
	}
	// Each of these changes which bytes or which files a checkout writes.
	for key, value := range map[string]string{"core.autocrlf": "false", "core.eol": "lf", "core.sparseCheckout": "false", "core.fileMode": "true"} {
		if out, err := g.run(g.Repo, "config", "--get", key); err == nil && strings.TrimSpace(out) != value {
			return modes{}, false
		}
	}
	return probe(g.Repo, parent)
}

// probe clones a file from the main checkout's volume into the pool's.
func probe(repo, parent string) (modes, bool) {
	src, dst := filepath.Join(repo, ".git", fmt.Sprintf("wt-probe-%d", os.Getpid())), filepath.Join(parent, fmt.Sprintf(".wt-probe-%d", os.Getpid()))
	defer os.Remove(src)
	defer os.Remove(dst)
	file, err := os.OpenFile(src, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o777)
	if err != nil {
		return modes{}, false
	}
	info, err := file.Stat()
	if closeErr := file.Close(); err != nil || closeErr != nil || clone(src, dst) != nil {
		return modes{}, false
	}
	return modes{plain: info.Mode() &^ 0o111, exec: info.Mode()}, true
}

type shared struct {
	path       string
	executable bool
	size       int64
}

// shareable lists the files whose bytes in the main checkout should be the bytes
// a checkout of path's HEAD would write: the same blob, unmodified as far as git
// knows, and not converted on the way out. They come in path order, because APFS
// took ten times as long to clone them in map order.
func (g *Git) shareable(path string) ([]shared, error) {
	have, err := g.index(g.Repo)
	if err != nil {
		return nil, err
	}
	changed, err := g.run(g.Repo, "diff-files", "--name-only", "-z")
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Split(changed, "\x00") {
		delete(have, name)
	}
	want, err := g.index(path)
	if err != nil {
		return nil, err
	}
	var names, blobs bytes.Buffer
	var files []shared
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if have[name] != want[name] {
			continue
		}
		mode, blob, _ := strings.Cut(want[name], " ")
		files = append(files, shared{path: name, executable: mode == "100755"})
		names.WriteString(name + "\x00")
		blobs.WriteString(blob + "\n")
	}
	// Only blobs that are checked out: asking for the size of one a partial
	// clone lacks fetches it.
	cmd := exec.Command(g.Binary, "cat-file", "--batch-check=%(objectsize)")
	cmd.Dir, cmd.Stdin = path, &blobs
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git cat-file: %w", err)
	}
	sizes := strings.Fields(string(out))
	if len(sizes) != len(files) {
		return nil, fmt.Errorf("git cat-file: %d sizes for %d files", len(sizes), len(files))
	}
	for i, size := range sizes {
		if files[i].size, err = strconv.ParseInt(size, 10, 64); err != nil {
			return nil, err
		}
	}
	// --cached, because the new worktree has no .gitattributes on disk yet.
	cmd = exec.Command(g.Binary, "check-attr", "--cached", "--stdin", "-z", "filter", "ident", "working-tree-encoding", "eol", "crlf")
	cmd.Dir, cmd.Stdin = path, &names
	if out, err = cmd.Output(); err != nil {
		return nil, fmt.Errorf("git check-attr: %w", err)
	}
	converted := map[string]bool{}
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		if converts(fields[i+1], fields[i+2]) {
			converted[fields[i]] = true
		}
	}
	return slices.DeleteFunc(files, func(f shared) bool { return converted[f.path] }), nil
}

func converts(attr, value string) bool {
	switch value {
	case "unspecified", "unset":
		return false
	}
	return attr != "eol" || value != "lf"
}

// index maps each regular file in dir's index to its mode and blob.
func (g *Git) index(dir string) (map[string]string, error) {
	out, err := g.run(dir, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	entries := map[string]string{}
	for _, record := range strings.Split(out, "\x00") {
		meta, name, ok := strings.Cut(record, "\t")
		if ok && strings.HasPrefix(meta, "100") && strings.HasSuffix(meta, " 0") {
			entries[name] = strings.TrimSuffix(meta, " 0")
		}
	}
	return entries, nil
}

// cloneAll clones what it can. A file it cannot clone is one git writes. A size
// other than the blob's means line endings git ignores when it hashes.
func cloneAll(from, to string, files []shared, modes modes) {
	made := ""
	for _, file := range files {
		if dir := filepath.Dir(file.path); dir != made {
			made = dir
			_ = os.MkdirAll(filepath.Join(to, dir), 0o777)
		}
	}
	work := make(chan shared)
	var wg sync.WaitGroup
	for range min(runtime.NumCPU(), 8) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for file := range work {
				src, dst := filepath.Join(from, file.path), filepath.Join(to, file.path)
				info, err := os.Lstat(src)
				if err != nil || info.Size() != file.size || !modes.allow(info, file.executable) || !cloneable(info) {
					continue
				}
				if clone(src, dst) == nil {
					// A clone is a new file that nothing has cached, and git
					// hashes on one core, so it would wait for each read.
					_, _ = os.ReadFile(dst)
				}
			}
		}()
	}
	for _, file := range files {
		work <- file
	}
	close(work)
	wg.Wait()
}
