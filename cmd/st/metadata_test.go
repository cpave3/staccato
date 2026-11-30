package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cpave3/staccato/internal/testutil"
)

// ---------------------------------------------------------------------------
// Stacks that travel between clones: several clones of one bare remote.
// ---------------------------------------------------------------------------

// clone is one working copy of a shared remote.
type clone struct {
	t   *testing.T
	dir string
}

// newRemote makes a bare remote whose trunk has one commit, and returns its
// path and the trunk's name.
func newRemote(t *testing.T) (string, string) {
	t.Helper()
	seed, err := testutil.NewGitRepo()
	if err != nil {
		t.Fatalf("NewGitRepo: %v", err)
	}
	t.Cleanup(seed.Cleanup)
	if err := seed.InitStack(); err != nil {
		t.Fatalf("InitStack: %v", err)
	}
	trunk, _ := seed.RunGit("rev-parse", "--abbrev-ref", "HEAD")
	bare := filepath.Join(t.TempDir(), "origin.git")
	if out, err := seed.RunGit("clone", "--quiet", "--bare", seed.Dir, bare); err != nil {
		t.Fatalf("bare clone: %v\n%s", err, out)
	}
	return bare, trunk
}

func cloneOf(t *testing.T, bare string, args ...string) *clone {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "clone")
	cmd := exec.Command("git", append(append([]string{"clone", "--quiet"}, args...), bare, dir)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	c := &clone{t, dir}
	c.git("config", "user.email", "test@example.com")
	c.git("config", "user.name", "Test User")
	return c
}

func (c *clone) git(args ...string) string {
	c.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		c.t.Fatalf("git %v in %s: %v\n%s", args, c.dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// try runs st and returns everything it printed, and its error.
func (c *clone) try(args ...string) (string, error) {
	c.t.Helper()
	cmd := exec.Command(stBinary, args...)
	cmd.Dir = c.dir
	setCoverEnv(cmd)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (c *clone) st(args ...string) string {
	c.t.Helper()
	out, err := c.try(args...)
	if err != nil {
		c.t.Fatalf("st %v in %s: %v\n%s", args, c.dir, err, out)
	}
	return out
}

func (c *clone) commit(file, content string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, file), []byte(content), 0o644); err != nil {
		c.t.Fatal(err)
	}
	c.git("add", ".")
	c.git("commit", "--quiet", "-m", "change "+file)
}

// stack creates a branch per name, each on the one before it, from the trunk.
func (c *clone) stack(names ...string) {
	c.t.Helper()
	for i, name := range names {
		if i == 0 {
			c.st("new", name)
		} else {
			c.st("append", name)
		}
		c.commit(name+".txt", name)
	}
}

// tree is the clone's stack as "child<parent" pairs, from st itself.
func (c *clone) parents() map[string]string {
	c.t.Helper()
	parents := map[string]string{}
	for name, b := range loadGraphInDir(c.t, c.dir).Branches {
		parents[name] = b.Parent
	}
	return parents
}

func (c *clone) wantParents(want map[string]string) {
	c.t.Helper()
	got := c.parents()
	if len(got) != len(want) {
		c.t.Fatalf("parents = %v, want %v", got, want)
	}
	for name, parent := range want {
		if got[name] != parent {
			c.t.Fatalf("parents = %v, want %v", got, want)
		}
	}
}

// remoteMeta is the metadata refs on the remote, by branch.
func (c *clone) remoteMeta() map[string]string {
	c.t.Helper()
	refs := map[string]string{}
	for _, line := range strings.Split(c.git("ls-remote", "origin", "refs/staccato/meta/*"), "\n") {
		if oid, ref, ok := strings.Cut(line, "\t"); ok {
			refs[strings.TrimPrefix(ref, "refs/staccato/meta/")] = oid
		}
	}
	return refs
}

func TestStackTravelsToAnExistingClone(t *testing.T) {
	bare, trunk := newRemote(t)
	a, b := cloneOf(t, bare), cloneOf(t, bare)
	b.st("log")

	a.stack("f1", "f2", "f3")
	a.st("sync")
	b.git("fetch", "--quiet")

	out := b.st("log")
	for _, name := range []string{"f1", "f2", "f3"} {
		assertContains(t, out, name)
	}
	b.wantParents(map[string]string{"f1": trunk, "f2": "f1", "f3": "f2"})

	// B can carry on: check out, restack onto a moved trunk, and add a branch.
	b.commit("trunk.txt", "moved")
	b.st("switch", "--help")
	b.git("checkout", "--quiet", "f3")
	b.st("restack")
	if _, err := exec.Command("git", "-C", b.dir, "merge-base", "--is-ancestor", trunk, "f1").CombinedOutput(); err != nil {
		t.Error("f1 was not restacked onto B's trunk")
	}
	if got := b.git("log", "--format=%s", "f2..f3"); got != "change f3.txt" {
		t.Errorf("f3 carries %q on top of f2, want only its own commit", got)
	}
	b.st("append", "f4")
}

func TestStackReachesABrandNewCloneOnItsFirstRun(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2", "f3")
	a.st("sync")

	c := cloneOf(t, bare)
	out := c.st("log")

	for _, name := range []string{"f1", "f2", "f3"} {
		assertContains(t, out, name)
	}
	c.wantParents(map[string]string{"f1": trunk, "f2": "f1", "f3": "f2"})
}
