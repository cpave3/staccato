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
	// Not the developer's, which 'st graph publish --global' would change.
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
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

// cloneOf makes a clone that publishes its stacks, as 'st graph publish' sets.
func cloneOf(t *testing.T, bare string, args ...string) *clone {
	t.Helper()
	c := localCloneOf(t, bare, args...)
	c.git("config", "staccato.publish", "true")
	return c
}

// localCloneOf makes a clone as git makes it.
func localCloneOf(t *testing.T, bare string, args ...string) *clone {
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

// gitIn runs git with stdin.
func (c *clone) gitIn(stdin string, args ...string) string {
	c.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		c.t.Fatalf("git %v in %s: %v", args, c.dir, err)
	}
	return strings.TrimSpace(string(out))
}

// gitFails runs a git command that has to fail.
func (c *clone) gitFails(args ...string) {
	c.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	if out, err := cmd.CombinedOutput(); err == nil {
		c.t.Fatalf("git %v in %s succeeded:\n%s", args, c.dir, out)
	}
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

func (c *clone) write(file, content string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, file), []byte(content), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

// graphFile writes the clone's graph.json, as an earlier st would have.
func (c *clone) graphFile(content string) {
	c.t.Helper()
	stack := filepath.Join(c.dir, ".git", "stack")
	if err := os.MkdirAll(stack, 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stack, "graph.json"), []byte(content), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *clone) commit(file, content string) {
	c.t.Helper()
	c.write(file, content)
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

func TestTwoClonesEditDifferentStacks(t *testing.T) {
	bare, trunk := newRemote(t)
	a, b := cloneOf(t, bare), cloneOf(t, bare)

	// Both build before either has seen the other.
	a.stack("a1", "a2")
	b.stack("b1", "b2")
	a.st("sync")
	b.st("sync")
	a.st("sync")

	want := map[string]string{"a1": trunk, "a2": "a1", "b1": trunk, "b2": "b1"}
	a.wantParents(want)
	b.wantParents(want)
	cloneOf(t, bare).wantParents(want)

	// And again, editing stacks that both know.
	a.st("append", "a3")
	a.commit("a3.txt", "a3")
	b.st("append", "b3")
	b.commit("b3.txt", "b3")
	a.st("sync")
	b.st("sync")
	want["a3"], want["b3"] = "a2", "b2"
	cloneOf(t, bare).wantParents(want)
}

func TestReparentReachesOtherClones(t *testing.T) {
	bare, trunk := newRemote(t)
	a, b := cloneOf(t, bare), cloneOf(t, bare)
	a.stack("f1", "f2")
	a.stack("g1")
	a.st("sync")
	a.git("checkout", "--quiet", "f2")
	a.st("sync")
	b.git("fetch", "--quiet")
	b.git("checkout", "--quiet", "f2")
	b.st("log")
	old := b.git("rev-parse", "f2")

	a.st("move", "--onto", "g1")
	a.st("sync")
	b.git("fetch", "--quiet")

	b.wantParents(map[string]string{"f1": trunk, "f2": "g1", "g1": trunk})
	// B's own f2 is still the old commit; restacking takes A's, not a copy of it.
	b.st("restack")
	got, want := b.git("rev-parse", "f2"), a.git("rev-parse", "f2")
	if got != want || want == old {
		t.Errorf("f2 in B is %s (was %s), want A's %s", got, old, want)
	}
}

func TestMetadataOnlyChangeLeavesTheBranchAlone(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	heads, meta := a.git("ls-remote", "--heads", "origin"), a.remoteMeta()
	b := cloneOf(t, bare)
	b.git("checkout", "--quiet", "f1")
	b.git("checkout", "--quiet", "f2")
	b.st("log")

	a.git("checkout", "--quiet", "f1")
	a.st("detach", "f1")
	a.git("checkout", "--quiet", trunk)
	a.st("sync")

	if got := a.git("ls-remote", "--heads", "origin"); got != heads {
		t.Errorf("branches on the remote changed:\n%s\nwant\n%s", got, heads)
	}
	after := a.remoteMeta()
	if _, still := after["f1"]; still {
		t.Error("f1 was detached, but its metadata is still on the remote")
	}
	if after["f2"] == meta["f2"] {
		t.Error("f2 was reparented, but its metadata on the remote is the old one")
	}
	cloneOf(t, bare).wantParents(map[string]string{"f2": trunk})
}

func TestADetachElsewhereDoesNotTakeABranchOutOfThisClone(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	b := cloneOf(t, bare)
	b.git("checkout", "--quiet", "f1")
	b.st("sync")
	a.git("checkout", "--quiet", "f2")
	a.st("detach", "f1")
	a.st("sync")

	for range 2 {
		out := b.st("sync")
		assertContains(t, out, "'f1' was taken out of its stack in another clone")
		b.wantParents(map[string]string{"f1": trunk, "f2": trunk})
	}
	// Keeping it here does not put it back for everybody.
	if _, back := b.remoteMeta()["f1"]; back {
		t.Error("B's sync published f1's metadata again")
	}
	b.commit("more.txt", "more")
	m := cloneOf(t, bare)
	m.commit("trunk.txt", "moved") // so that B restacks f1
	m.git("push", "--quiet", "origin", trunk)
	b.st("sync")
	if got := b.git("ls-remote", "origin", "refs/heads/f1")[:40]; got != b.git("rev-parse", "f1") {
		t.Error("B can no longer push f1")
	}
	if _, back := b.remoteMeta()["f1"]; back {
		t.Error("B's restack published f1's metadata again")
	}
	a.wantParents(map[string]string{"f2": trunk})

	b.st("detach", "f1")
	if out := b.st("sync"); strings.Contains(out, "was taken out") {
		t.Errorf("still reported after the detach:\n%s", out)
	}
	b.wantParents(map[string]string{"f2": trunk})
}

func TestUnpushedEditIsKeptAndTheOtherReported(t *testing.T) {
	bare, trunk := newRemote(t)
	a, b := cloneOf(t, bare), cloneOf(t, bare)
	a.stack("f1", "f2", "f3")
	a.st("sync")
	b.git("fetch", "--quiet")
	b.git("checkout", "--quiet", "f3")
	b.st("log")

	b.st("move", "--onto", trunk)
	if out := b.st("log"); strings.Contains(out, "'f3' was stacked") {
		t.Errorf("an edit only made here was reported as contradicted:\n%s", out)
	}
	a.st("move", "--onto", "f1")
	a.st("sync")
	b.git("fetch", "--quiet", "--prune")

	out := b.st("log")
	assertContains(t, out, "'f3' was stacked on '"+trunk+"' here and on 'f1' on origin")
	b.wantParents(map[string]string{"f1": trunk, "f2": "f1", "f3": trunk})
	b.st("sync")
	cloneOf(t, bare).wantParents(map[string]string{"f1": trunk, "f2": "f1", "f3": trunk})
}

func TestSyncDoesNotOverwriteABranchBothSidesChanged(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1")
	a.st("sync")
	b := cloneOf(t, bare)
	b.git("checkout", "--quiet", "f1")
	b.st("sync")

	a.commit("from-a.txt", "a")
	a.st("sync")
	b.commit("from-b.txt", "b")
	b.git("fetch", "--quiet") // so that a bare --force-with-lease would pass
	out, err := b.try("sync")

	if err == nil {
		t.Errorf("sync exited 0:\n%s", out)
	}
	assertContains(t, out, "f1 was changed here and on origin")
	if got := a.git("ls-remote", "origin", "refs/heads/f1")[:40]; got != a.git("rev-parse", "f1") {
		t.Errorf("f1 on the remote is %s, want A's", got)
	}
}

func TestSyncHoldsBackTheBranchesAboveOneBothSidesChanged(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	b := cloneOf(t, bare)
	b.git("checkout", "--quiet", "f1")
	b.git("checkout", "--quiet", "f2")
	b.st("sync")

	a.git("checkout", "--quiet", "f1")
	a.commit("from-a.txt", "a")
	a.git("checkout", "--quiet", "f2")
	a.st("sync")
	b.git("checkout", "--quiet", "f1")
	b.commit("from-b.txt", "b")
	b.git("checkout", "--quiet", "f2")
	mine := b.git("rev-parse", "f1")
	before := a.git("ls-remote", "origin")

	for _, sync := range []string{"first", "second"} {
		out, err := b.try("sync")
		if err == nil {
			t.Errorf("the %s sync exited 0:\n%s", sync, out)
		}
		assertContains(t, out, "f1 was changed here and on origin")
	}
	// f2 worked on here is held back as well, and said to be.
	b.commit("f2-from-b.txt", "b")
	out, _ := b.try("sync")
	assertContains(t, out, "failed to push f2")

	if after := a.git("ls-remote", "origin"); after != before {
		t.Errorf("the remote changed:\n%s\nwant\n%s", after, before)
	}
	if got := b.git("rev-parse", "f1"); got != mine {
		t.Error("sync rewrote the f1 that has to be reconciled by hand")
	}

	// Once f1 is reconciled, both go out, with everybody's work.
	b.git("checkout", "--quiet", "f1")
	b.git("rebase", "--quiet", "origin/f1")
	b.git("checkout", "--quiet", "f2")
	b.st("sync")
	for _, file := range []string{"from-a.txt", "from-b.txt", "f2-from-b.txt"} {
		b.git("cat-file", "-e", "origin/f2:"+file)
	}
}

func TestSyncOnTheTrunkWithABranchWhoseParentWasNeverCheckedOut(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2", "f3")
	a.st("sync")
	heads := a.git("ls-remote", "--heads", "origin")
	c := cloneOf(t, bare)
	c.git("checkout", "--quiet", "f2")
	c.git("checkout", "--quiet", trunk)

	c.st("sync")

	if got := c.git("ls-remote", "--heads", "origin"); got != heads {
		t.Errorf("branches on the remote changed:\n%s\nwant\n%s", got, heads)
	}
	if got := c.git("for-each-ref", "refs/heads/f3"); got != "" {
		t.Errorf("sync created f3, which nothing here needs: %s", got)
	}
}

func TestSyncWhereTheParentCannotBeCreated(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	c := cloneOf(t, bare, "--single-branch", "--branch", "f2")
	c.commit("more.txt", "more")

	out := c.st("sync")

	assertContains(t, out, "f2 was not restacked")
	if got := c.git("ls-remote", "origin", "refs/heads/f2")[:40]; got != c.git("rev-parse", "f2") {
		t.Error("f2 was not pushed")
	}
}

func TestMetadataChangedSinceTheFetchIsNotOverwritten(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1")
	// Another clone publishes metadata for f1 between A's fetch and A's push.
	hook := "#!/bin/sh\ncat >/dev/null\nrm -f \"$0\"\n" +
		"git --git-dir='" + bare + "' update-ref refs/staccato/meta/f1 $(echo '{}' | git --git-dir='" + bare + "' hash-object -w --stdin)\n"
	if err := os.WriteFile(filepath.Join(a.dir, ".git", "hooks", "pre-push"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := a.try("sync"); err == nil {
		t.Errorf("sync succeeded although the metadata on the remote had changed:\n%s", out)
	}
	if out := a.git("ls-remote", "--heads", "origin", "f1"); out != "" {
		t.Errorf("the branch was pushed without its metadata: %s", out)
	}
}

func TestMergedBranchIsPrunedEverywhere(t *testing.T) {
	bare, trunk := newRemote(t)
	a, b := cloneOf(t, bare), cloneOf(t, bare)
	a.stack("f1", "f2", "f3")
	a.st("sync")
	b.git("fetch", "--quiet")
	b.git("checkout", "--quiet", "f1")
	b.git("checkout", "--quiet", "f2")
	b.st("log")
	c := cloneOf(t, bare)
	c.st("log")

	mergeOnRemote(t, bare, trunk, "f1")
	a.st("sync")

	want := map[string]string{"f2": trunk, "f3": "f2"}
	a.wantParents(want)
	if _, still := a.remoteMeta()["f1"]; still {
		t.Error("f1's metadata is still on the remote after the sync")
	}
	for _, other := range []*clone{b, c} {
		other.st("sync")
		other.wantParents(want)
		if got := other.git("for-each-ref", "refs/staccato/meta/f1", "refs/staccato-remote/origin/f1"); got != "" {
			t.Errorf("f1's metadata is still in a clone after its sync: %s", got)
		}
	}
	if b.git("for-each-ref", "refs/heads/f1") != "" {
		t.Error("B still has the merged f1")
	}
	// B took A's restacked branches instead of pushing its old ones.
	if got, want := b.git("rev-parse", "f2"), a.git("rev-parse", "f2"); got != want {
		t.Errorf("f2 in B is %s, want A's %s", got, want)
	}
	if got := strings.Fields(b.git("ls-remote", "origin", "refs/heads/f2"))[0]; got != a.git("rev-parse", "f2") {
		t.Error("B's sync replaced A's f2 on the remote")
	}
}

func TestSyncPrunesABranchOnlyTheRemoteHad(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	c := cloneOf(t, bare)
	c.st("log")

	// A never syncs again; C has neither branch.
	mergeOnRemote(t, bare, trunk, "f1")
	c.st("sync")

	c.wantParents(map[string]string{"f2": trunk})
	if _, still := c.remoteMeta()["f1"]; still {
		t.Error("f1's metadata is still on the remote")
	}
}

func TestSyncInASingleBranchCloneKeepsOtherStacks(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	before := a.remoteMeta()

	c := cloneOf(t, bare, "--single-branch")
	c.st("sync")

	if after := c.remoteMeta(); len(after) != len(before) {
		t.Errorf("metadata on the remote = %v, want %v", after, before)
	}
}

func TestSyncOnTheTrunkLeavesStacksItDoesNotHave(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	heads := a.git("ls-remote", "--heads", "origin")

	c := cloneOf(t, bare)
	c.st("sync")

	if got := c.git("ls-remote", "--heads", "origin"); got != heads {
		t.Errorf("branches on the remote changed:\n%s\nwant\n%s", got, heads)
	}
	if got := c.git("for-each-ref", "refs/heads/f1"); got != "" {
		t.Errorf("sync on the trunk created f1: %s", got)
	}
}

func TestSyncTakesCommitsPublishedElsewhere(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1")
	a.st("sync")
	b := cloneOf(t, bare)
	b.git("checkout", "--quiet", "f1")
	b.st("sync")

	a.commit("more.txt", "more")
	a.st("sync")
	b.st("sync")

	for _, c := range []*clone{a, b} {
		if got := c.git("rev-parse", "f1"); got != a.git("ls-remote", "origin", "refs/heads/f1")[:40] {
			t.Errorf("f1 is %s, not what is on the remote", got)
		}
	}
	if _, err := os.Stat(filepath.Join(b.dir, "more.txt")); err != nil {
		t.Error("B's working tree does not have A's commit")
	}
}

func TestSyncStillPublishesADroppedCommit(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1")
	a.commit("extra.txt", "extra")
	a.st("sync")

	a.git("reset", "--quiet", "--hard", "HEAD~1")
	want := a.git("rev-parse", "f1")
	a.st("sync")

	if got := a.git("ls-remote", "origin", "refs/heads/f1")[:40]; got != want {
		t.Errorf("f1 on the remote is %s, want the shortened %s", got, want)
	}
}

func TestRemoteThatRefusesMetadataStillGetsTheBranch(t *testing.T) {
	bare, _ := newRemote(t)
	hook := "#!/bin/sh\ncase $1 in refs/staccato/*) echo no >&2; exit 1;; esac\n"
	if err := os.WriteFile(filepath.Join(bare, "hooks", "update"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	a := cloneOf(t, bare)
	a.stack("f1")

	out, err := a.try("sync")

	if err == nil {
		t.Error("sync exited 0 although the metadata was refused")
	}
	assertContains(t, out, "failed to push refs/staccato/meta/f1: ! [remote rejected]")
	if a.git("ls-remote", "--heads", "origin", "f1") == "" {
		t.Error("f1 was not pushed")
	}
}

func TestFirstRunMigratesALocalGraph(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	base := a.git("rev-parse", trunk)
	a.git("checkout", "--quiet", "-b", "f1")
	a.commit("f1.txt", "f1")
	f1 := a.git("rev-parse", "f1")
	a.git("checkout", "--quiet", "-b", "f2")
	a.commit("f2.txt", "f2")
	a.git("push", "--quiet", "origin", "f1", "f2")
	// What an earlier st left behind.
	stack := filepath.Join(a.dir, ".git", "stack")
	os.MkdirAll(stack, 0o755)
	os.WriteFile(filepath.Join(stack, "graph.json"), []byte(`{"version":1,"root":"`+trunk+`","branches":{
		"f1":{"name":"f1","parent":"`+trunk+`","base_sha":"`+base+`","head_sha":"`+f1+`"},
		"f2":{"name":"f2","parent":"f1","base_sha":"`+f1+`","head_sha":"`+a.git("rev-parse", "f2")+`"}}}`), 0o644)

	a.st("log")

	want := `{"format":1,"parent":"f1","base":"` + f1 + `","trunk":"` + trunk + `"}`
	if got := a.git("cat-file", "blob", "refs/staccato/meta/f2"); got != want {
		t.Errorf("f2's metadata = %s\nwant %s", got, want)
	}
	if len(a.remoteMeta()) != 0 {
		t.Error("the first run pushed")
	}
	a.git("checkout", "--quiet", trunk)
	a.st("sync")
	cloneOf(t, bare).wantParents(map[string]string{"f1": trunk, "f2": "f1"})
}

// localGraph writes the graph an earlier st would have left in the clone, as
// "branch<parent" pairs, and returns the trunk's commit it bases them on.
func (c *clone) localGraph(trunk string, pairs ...string) {
	c.t.Helper()
	base := c.git("rev-parse", trunk)
	var entries []string
	for _, pair := range pairs {
		name, parent, _ := strings.Cut(pair, "<")
		entries = append(entries, `"`+name+`":{"name":"`+name+`","parent":"`+parent+`","base_sha":"`+base+`","head_sha":"`+base+`"}`)
	}
	c.graphFile(`{"version":1,"root":"` + trunk + `","branches":{` + strings.Join(entries, ",") + `}}`)
}

func TestExistingStackWithAStaleEntryKeepsWorking(t *testing.T) {
	for _, when := range []string{"before the first run", "after it"} {
		bare, trunk := newRemote(t)
		c := cloneOf(t, bare)
		c.git("branch", "--quiet", "f1")
		c.git("branch", "--quiet", "old")
		c.localGraph(trunk, "f1<"+trunk, "old<f1")
		if when == "after it" {
			c.st("log")
		}
		// 'old' was deleted with git; its name is now a directory.
		c.git("branch", "--quiet", "-D", "old")
		c.git("checkout", "--quiet", "-b", "old/api", "f1")

		c.st("attach", "old/api", "--parent", "f1")

		c.wantParents(map[string]string{"f1": trunk, "old": "f1", "old/api": "f1"})
		c.commit("api.txt", "api")
		c.st("sync")
		fresh := cloneOf(t, bare)
		if got := fresh.parents()["old/api"]; got != "f1" {
			t.Errorf("%s: old/api is stacked on %q in a fresh clone, want f1", when, got)
		}
	}
}

func TestStackingOnABranchDetachedElsewherePublishesAWholeStack(t *testing.T) {
	for _, publish := range []string{"sync", "pr make"} {
		a, bare, trunk := looseStack(t)
		a.stack("f1")
		a.st("sync")
		b := cloneOf(t, bare)
		b.git("checkout", "--quiet", "f1")
		b.st("sync")
		a.st("detach", "f1")
		a.git("checkout", "--quiet", trunk)
		a.st("sync")
		b.st("sync")

		b.st("append", "f2")
		b.commit("f2.txt", "f2")
		if publish == "sync" {
			b.st("sync")
		} else {
			bin := t.TempDir()
			os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			b.st("pr", "make", "--title", "x", "--description", "y")
		}

		cloneOf(t, bare).wantParents(map[string]string{"f1": trunk, "f2": "f1"})
	}
}

func TestMetadataThatCannotBeWrittenDoesNotStopACommand(t *testing.T) {
	bare, trunk := newRemote(t)
	c := cloneOf(t, bare)
	c.stack("f1")
	// A leftover lock, as after a crash.
	lock := filepath.Join(c.dir, ".git", "refs", "staccato", "meta", "f2.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	out := c.st("append", "f2")

	assertContains(t, out, "stack metadata")
	c.wantParents(map[string]string{"f1": trunk, "f2": "f1"})
	os.Remove(lock)
	c.st("log")
	if c.git("for-each-ref", "refs/staccato/meta/f2") == "" {
		t.Error("the metadata was not written once it could be")
	}
}

func TestAnEditByAnEarlierStIsPublished(t *testing.T) {
	bare, trunk := newRemote(t)
	c := cloneOf(t, bare)
	c.git("branch", "--quiet", "f1")
	c.git("checkout", "--quiet", "-b", "f2")
	c.commit("f2.txt", "f2")
	c.git("push", "--quiet", "origin", "f1", "f2")
	c.localGraph(trunk, "f1<"+trunk, "f2<f1")
	c.st("log")

	c.localGraph(trunk, "f1<"+trunk, "f2<"+trunk)
	c.st("sync")

	if got := cloneOf(t, bare).parents()["f2"]; got != trunk {
		t.Errorf("f2 is stacked on %q in a fresh clone, want %s", got, trunk)
	}
}

func TestExistingSharedGraphMigrates(t *testing.T) {
	bare, trunk := newRemote(t)
	c := cloneOf(t, bare)
	c.git("checkout", "--quiet", "-b", "f1")
	c.commit("f1.txt", "f1")
	c.localGraph(trunk, "f1<"+trunk)
	c.st("graph", "share")
	// What an earlier st configured, and no metadata yet.
	c.git("config", "--add", "remote.origin.fetch", "+refs/staccato/*:refs/staccato/*")
	c.git("update-ref", "-d", "refs/staccato/meta/f1")

	c.st("sync")

	c.wantParents(map[string]string{"f1": trunk})
	assertContains(t, c.st("graph", "which"), "Shared")
	cloneOf(t, bare).wantParents(map[string]string{"f1": trunk})
}

// lockMeta leaves a lock on a branch's metadata ref, as after a crash, and
// returns what removes it.
func (c *clone) lockMeta(name string) func() {
	c.t.Helper()
	lock := filepath.Join(c.dir, ".git", "refs", "staccato", "meta", name+".lock")
	os.MkdirAll(filepath.Dir(lock), 0o755)
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		c.t.Fatal(err)
	}
	return func() { os.Remove(lock) }
}

func TestDetachWhoseMetadataCouldNotBeWrittenIsRetried(t *testing.T) {
	bare, trunk := newRemote(t)
	c := cloneOf(t, bare)
	c.stack("f1")
	c.st("sync")
	unlock := c.lockMeta("f1")

	c.st("detach", "f1")
	c.wantParents(map[string]string{}) // still locked
	c.git("checkout", "--quiet", trunk)
	c.try("sync")
	c.wantParents(map[string]string{})
	unlock()
	c.st("log")

	c.wantParents(map[string]string{})
	if got := c.git("for-each-ref", "refs/staccato/meta/f1"); got != "" {
		t.Errorf("f1 still has metadata: %s", got)
	}
	c.st("sync")
	if len(c.remoteMeta()) != 0 {
		t.Error("the detach did not reach the remote")
	}
}

func TestRestackWhoseMetadataCouldNotBeWrittenIsRetried(t *testing.T) {
	bare, trunk := newRemote(t)
	c := cloneOf(t, bare)
	c.stack("f1")
	c.st("sync")
	published := c.remoteMeta()["f1"]
	m := cloneOf(t, bare)
	m.commit("trunk.txt", "moved")
	m.git("push", "--quiet", "origin", trunk)
	c.git("fetch", "--quiet", "origin", trunk+":"+trunk)
	unlock := c.lockMeta("f1")

	c.st("restack")
	out, err := c.try("sync")

	if err == nil {
		t.Errorf("sync exited 0 although f1's metadata could not be published:\n%s", out)
	}
	if got := c.remoteMeta()["f1"]; got != published {
		t.Error("sync published metadata while the local one was outdated")
	}
	if got := c.git("ls-remote", "origin", "refs/heads/f1")[:40]; got != c.git("rev-parse", "f1") {
		t.Error("the branch itself was not pushed")
	}
	unlock()
	c.st("log")
	assertContains(t, c.git("cat-file", "blob", "refs/staccato/meta/f1"), `"base":"`+c.git("rev-parse", trunk)+`"`)
	c.st("sync")
	if got := c.remoteMeta()["f1"]; got != c.git("rev-parse", "refs/staccato/meta/f1") {
		t.Error("the retried metadata did not reach the remote")
	}
}

func TestOutdatedMetadataIsNotPublishedForANewBranch(t *testing.T) {
	bare, trunk := newRemote(t)
	c := cloneOf(t, bare)
	c.stack("f1")
	c.git("checkout", "--quiet", trunk)
	c.commit("trunk.txt", "moved")
	c.git("push", "--quiet", "origin", trunk)
	c.git("checkout", "--quiet", "f1")
	unlock := c.lockMeta("f1")
	c.st("restack")

	c.try("sync")

	if got := c.remoteMeta(); len(got) != 0 {
		t.Errorf("sync published metadata with the base before the restack: %v", got)
	}
	unlock()
	c.st("sync")
	cloneOf(t, bare).wantParents(map[string]string{"f1": trunk})
}

func TestFetchedMetadataThatCouldNotBeWrittenIsRetried(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1")
	a.stack("g1")
	a.st("sync")
	a.git("checkout", "--quiet", "f1")
	a.st("sync")
	b := cloneOf(t, bare)
	b.st("log")
	a.st("move", "--onto", "g1")
	a.st("sync")
	b.git("fetch", "--quiet")
	unlock := b.lockMeta("f1")

	b.wantParents(map[string]string{"f1": "g1", "g1": trunk})
	unlock()
	out := b.st("log")

	if strings.Contains(out, "was stacked on") {
		t.Errorf("origin's metadata was taken for an edit made here:\n%s", out)
	}
	if got, want := b.git("rev-parse", "refs/staccato/meta/f1"), a.git("rev-parse", "refs/staccato/meta/f1"); got != want {
		t.Errorf("f1's metadata is %s, want origin's %s", got, want)
	}
}

func TestRefspecIsAddedOnce(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)

	first, second := a.st("log"), a.st("log")

	assertContains(t, first, "st now fetches stack metadata")
	if strings.Contains(second, "st now fetches") {
		t.Errorf("said twice:\n%s", second)
	}
	specs := strings.Split(a.git("config", "--get-all", "remote.origin.fetch"), "\n")
	count := 0
	for _, spec := range specs {
		if spec == "+refs/staccato/meta/*:refs/staccato-remote/origin/*" {
			count++
		}
	}
	if count != 1 || len(specs) != 2 {
		t.Errorf("fetch refspecs = %q, want the branches' and the metadata's, once each", specs)
	}
}

func TestLegacyRefspecIsNarrowed(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1")
	a.git("config", "--add", "remote.origin.fetch", "+refs/staccato/*:refs/staccato/*")

	a.st("log")
	a.git("fetch", "--quiet", "--prune")

	// The old refspec would have pruned the metadata, which is not pushed yet.
	if a.git("for-each-ref", "refs/staccato/meta/f1") == "" {
		t.Error("a fetch pruned metadata that was never pushed")
	}
	a.wantParents(map[string]string{"f1": trunk})
}

func TestFetchedMetadataIsCheckedBeforeUse(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1")
	a.st("sync")
	base := a.git("rev-parse", trunk)
	publish := func(name, doc string) {
		cmd := exec.Command("git", "hash-object", "-w", "--stdin")
		cmd.Dir, cmd.Stdin = bare, strings.NewReader(doc)
		oid, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		a.git("--git-dir", bare, "update-ref", "refs/staccato/meta/"+name, strings.TrimSpace(string(oid)))
	}
	publish("evil", `{"format":1,"parent":"--exec=boom","base":"`+base+`","trunk":"`+trunk+`"}`)
	publish("newer", `{"format":2,"parent":"`+trunk+`","base":"`+base+`","trunk":"`+trunk+`"}`)
	publish("x", `{"format":1,"parent":"y","base":"`+base+`","trunk":"`+trunk+`"}`)
	publish("y", `{"format":1,"parent":"x","base":"`+base+`","trunk":"`+trunk+`"}`)

	c := cloneOf(t, bare)
	out := c.st("log")

	assertContains(t, out, "not a valid branch name")
	assertContains(t, out, "needs a newer st")
	c.wantParents(map[string]string{"f1": trunk})

	// Metadata that would close a loop through a stack already here.
	publish("f2", `{"format":1,"parent":"f1","base":"`+base+`","trunk":"`+trunk+`"}`)
	c.git("fetch", "--quiet")
	c.wantParents(map[string]string{"f1": trunk, "f2": "f1"})
	publish("f1", `{"format":1,"parent":"f2","base":"`+base+`","trunk":"`+trunk+`"}`)
	c.git("fetch", "--quiet")
	c.wantParents(map[string]string{"f1": trunk, "f2": "f1"})
}

// mergeOnRemote merges branch into trunk with a merge commit and deletes it,
// as GitHub does, without st.
func mergeOnRemote(t *testing.T, bare, trunk, branch string) {
	t.Helper()
	m := cloneOf(t, bare)
	m.git("merge", "--quiet", "--no-ff", "-m", "merge "+branch, "origin/"+branch)
	m.git("push", "--quiet", "origin", trunk, ":"+branch)
}

// fakeGitHub puts a gh on the PATH whose 'pr list' prints prs.
func fakeGitHub(t *testing.T, prs string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$1 $2\" = 'pr list' ] || { echo \"unexpected: $*\" >&2; exit 1; }\ncat <<'JSON'\n" + prs + "\nJSON\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// looseStack publishes branches stacked on each other without any metadata,
// and returns a clone of the remote, which looks like one on GitHub.
func looseStack(t *testing.T, names ...string) (*clone, string, string) {
	t.Helper()
	plain, trunk := newRemote(t)
	bare := filepath.Join(t.TempDir(), "github.com", "acme", "repo.git")
	os.MkdirAll(filepath.Dir(bare), 0o755)
	if err := os.Rename(plain, bare); err != nil {
		t.Fatal(err)
	}
	m := cloneOf(t, bare)
	for _, name := range names {
		m.git("checkout", "--quiet", "-b", name)
		m.commit(name+".txt", name)
		m.git("push", "--quiet", "origin", name)
	}
	return cloneOf(t, bare), bare, trunk
}

func prJSON(number, head, base string) string {
	return `{"number":` + number + `,"headRefName":"` + head + `","baseRefName":"` + base + `","isCrossRepository":false}`
}

func TestGraphRepairFromPRs(t *testing.T) {
	c, bare, trunk := looseStack(t, "f1", "f2", "f3")
	fakeGitHub(t, "["+strings.Join([]string{
		prJSON("3", "f3", "f2"), prJSON("2", "f2", "f1"), prJSON("1", "f1", trunk),
		prJSON("9", "lonely", trunk),
		`{"number":8,"headRefName":"f1","baseRefName":"f3","isCrossRepository":true}`,
	}, ",")+"]")

	out := c.st("graph", "repair", "--from-prs", "--dry-run")
	assertContains(t, out, "f3")
	if len(c.remoteMeta()) != 0 || len(c.parents()) != 0 {
		t.Error("the dry run changed something")
	}

	c.st("graph", "repair", "--from-prs")

	want := map[string]string{"f1": trunk, "f2": "f1", "f3": "f2"}
	c.wantParents(want)
	other := cloneOf(t, bare)
	other.wantParents(want)
	// The rebuilt bases are good enough to restack on.
	other.commit("trunk.txt", "moved")
	other.git("checkout", "--quiet", "f3")
	other.st("restack")
	if got := other.git("log", "--format=%s", "f2..f3"); got != "change f3.txt" {
		t.Errorf("f3 carries %q on top of f2, want only its own commit", got)
	}
	assertContains(t, c.st("graph", "repair", "--from-prs"), "Nothing to repair")
}

func TestGraphRepairFromPRsKeepsWhatIsThere(t *testing.T) {
	c, bare, trunk := looseStack(t, "f1", "f2", "f3")
	c.git("checkout", "--quiet", "f2")
	c.git("branch", "--quiet", "f1", "origin/f1")
	c.st("attach", "f1", "--parent", trunk)
	c.st("attach", "f2", "--parent", "f1")
	fakeGitHub(t, "["+prJSON("2", "f2", trunk)+","+prJSON("3", "f3", "f2")+","+prJSON("7", "top", "gone")+","+prJSON("8", "over", "top")+"]")

	out := c.st("graph", "repair", "--from-prs")

	assertContains(t, out, "f2: its pull request is into "+trunk+", but it is stacked on f1")
	assertContains(t, out, "top: ")
	cloneOf(t, bare).wantParents(map[string]string{"f1": trunk, "f2": "f1", "f3": "f2"})
}

func TestPRMakePushesTheMetadata(t *testing.T) {
	c, bare, trunk := looseStack(t)
	c.stack("f1")
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	c.st("pr", "make", "--title", "x", "--description", "y")

	cloneOf(t, bare).wantParents(map[string]string{"f1": trunk})
}

func TestCommandsWorkOnBranchesOnlyOriginHas(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2", "f3")
	a.st("sync")

	for _, args := range [][]string{
		{"exec", "true"},
		{"graph", "export"},
		{"up"}, // from f2 to f3
		{"down"},
		{"split", "describe"},
		{"stat"},
		{"graph", "which"},
		{"log", "--json"},
		{"backup"},
		{"graph", "repair"},
		{"insert", "f0"},
	} {
		c := cloneOf(t, bare)
		c.git("checkout", "--quiet", "f2")
		c.st(args...)
	}
}

func TestExecOnTheTrunkLeavesStacksItDoesNotHave(t *testing.T) {
	bare, _ := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	c := cloneOf(t, bare)
	c.stack("mine")
	c.git("checkout", "--quiet", "-")

	out := c.st("exec", "true")

	if strings.Contains(out, "f2") {
		t.Errorf("exec ran on a branch this clone does not have:\n%s", out)
	}
}
