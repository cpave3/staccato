package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// A branch renamed in one clone, and the other clones that publish.
// ---------------------------------------------------------------------------

// renamedPair is two clones with the published stack f1 <- f2 <- f3, of which
// the first has renamed f2 to g2 and synced. edit, if there is one, is run in
// between.
func renamedPair(t *testing.T, edit func(a *clone)) (a, b *clone, bare, trunk string) {
	t.Helper()
	a, b, bare, trunk = pair(t, "f1", "f2", "f3")
	a.git("checkout", "--quiet", "f2")
	a.st("rename", "g2")
	if edit != nil {
		edit(a)
	}
	a.st("sync")
	return a, b, bare, trunk
}

// hasBranch reports whether the clone has a local branch.
func (c *clone) hasBranch(name string) bool {
	c.t.Helper()
	return c.git("for-each-ref", "--format=%(refname)", "refs/heads/"+name) == "refs/heads/"+name
}

// wantFollowed checks that a clone has g2 in f2's place, and only that.
func (c *clone) wantFollowed(trunk string) {
	c.t.Helper()
	c.wantParents(map[string]string{"f1": trunk, "g2": "f1", "f3": "g2"})
	if c.hasBranch("f2") || !c.hasBranch("g2") {
		c.t.Errorf("local branches:\n%s\nwant g2 in place of f2", c.git("branch"))
	}
	if _, there := c.remoteMeta()["f2"]; there {
		c.t.Error("there is metadata of f2 on the remote")
	}
}

// wantQuietSync checks that a sync has nothing left to say of the rename.
func (c *clone) wantQuietSync() {
	c.t.Helper()
	if out := c.st("sync"); strings.Contains(out, "f2") {
		c.t.Errorf("a second sync still speaks of f2:\n%s", out)
	}
}

func TestRenameReachesAnotherClone(t *testing.T) {
	a, b, bare, trunk := renamedPair(t, nil)
	old := b.onRemote("f2")
	b.git("checkout", "--quiet", "f3")

	out := b.st("sync")

	assertContains(t, out, "Renamed 'f2' to 'g2'")
	b.wantFollowed(trunk)
	if got, want := b.git("rev-parse", "g2"), a.git("rev-parse", "g2"); got != want {
		t.Errorf("g2 is at %s, want %s", got, want)
	}
	if got := b.git("rev-parse", "--abbrev-ref", "g2@{upstream}"); got != "origin/g2" {
		t.Errorf("g2 tracks %s, want origin/g2", got)
	}
	if got := b.onRemote("f2"); got != old {
		t.Errorf("f2 on the remote went from %s to %q", old, got)
	}
	b.wantQuietSync()
	a.wantQuietSync()
	a.wantFollowed(trunk)
	cloneOf(t, bare).wantParents(map[string]string{"f1": trunk, "g2": "f1", "f3": "g2"})
}

func TestRenameReachesACloneStandingOnTheBranch(t *testing.T) {
	_, b, _, trunk := renamedPair(t, nil)
	b.git("checkout", "--quiet", "f2")

	b.st("sync")

	b.wantFollowed(trunk)
	if got := b.git("symbolic-ref", "--short", "HEAD"); got != "g2" {
		t.Errorf("HEAD is on %s, want g2", got)
	}
	b.wantQuietSync()
}

func TestRenameReachesACloneWithAChildOfItsOwn(t *testing.T) {
	a, b, _, trunk := renamedPair(t, nil)
	b.git("checkout", "--quiet", "f2")
	b.st("append", "mine")
	b.commit("mine.txt", "mine")

	b.st("sync")

	want := map[string]string{"f1": trunk, "g2": "f1", "f3": "g2", "mine": "g2"}
	b.wantParents(want)
	if got := b.git("log", "--format=%s", "g2..mine"); got != "change mine.txt" {
		t.Errorf("mine carries %q on top of g2", got)
	}
	if _, back := b.remoteMeta()["f2"]; back {
		t.Error("B published f2 again")
	}
	a.st("sync")
	a.wantParents(want)
}

func TestRenameOfABranchThatIsAlsoAmendedReachesAnotherClone(t *testing.T) {
	a, b, _, trunk := renamedPair(t, func(a *clone) {
		a.write("f2.txt", "amended")
		a.git("commit", "--quiet", "-a", "--amend", "-m", "f2 again")
		a.git("checkout", "--quiet", "f3")
	})
	b.git("checkout", "--quiet", "f3")

	b.st("sync")

	b.wantFollowed(trunk)
	for _, name := range []string{"g2", "f3"} {
		if got, want := b.git("rev-parse", name), a.git("rev-parse", name); got != want {
			t.Errorf("%s is at %s, want A's %s", name, got, want)
		}
	}
}

func TestRenameOfABranchThatIsAlsoRestackedReachesAnotherClone(t *testing.T) {
	var bareDir string
	a, b, bare, trunk := pair(t, "f1", "f2", "f3")
	bareDir = bare
	a.git("checkout", "--quiet", "f2")
	a.st("rename", "g2")
	moveTrunk(t, bareDir, trunk, "trunk.txt")
	a.st("sync")
	b.git("checkout", "--quiet", "f3")

	b.st("sync")

	b.wantFollowed(trunk)
	for _, name := range []string{"f1", "g2", "f3"} {
		if got, want := b.git("rev-parse", name), a.git("rev-parse", name); got != want {
			t.Errorf("%s is at %s, want A's %s", name, got, want)
		}
	}
	ga, gb := a.state().graph, b.state().graph
	for _, name := range []string{"f1", "g2", "f3"} {
		if ga[name].BaseSHA != gb[name].BaseSHA {
			t.Errorf("the base of %s is %s, want A's %s", name, gb[name].BaseSHA, ga[name].BaseSHA)
		}
	}
	before := b.remoteMeta()
	b.wantQuietSync()
	if after := b.remoteMeta(); after["g2"] != before["g2"] {
		t.Error("B went on editing the metadata of g2")
	}
}

func TestRenameReachesACloneThatRestackedBeforeItHeard(t *testing.T) {
	a, b, bare, trunk := renamedPair(t, nil)
	b.git("checkout", "--quiet", trunk)
	moveTrunk(t, bare, trunk, "trunk.txt")
	b.git("fetch", "--quiet", "origin", trunk)
	b.git("merge", "--quiet", "--ff-only", "FETCH_HEAD")
	b.git("checkout", "--quiet", "f3")
	b.st("restack")

	b.st("sync")

	b.wantFollowed(trunk)
	if got := b.git("log", "--format=%s", "f1..g2"); got != "change f2.txt" {
		t.Errorf("g2 carries %q on top of f1", got)
	}
	// B's restack is published with the commits it made.
	if doc := b.git("cat-file", "blob", b.remoteMeta()["g2"]); !strings.Contains(doc, b.onRemote("f1")) {
		t.Errorf("g2's metadata does not have B's f1 as its base:\n%s", doc)
	}
	a.st("sync")
	a.wantFollowed(trunk)
}

// wantUnedited checks that the clone has no edit of g2's place in the stack.
func (c *clone) wantUnedited() {
	c.t.Helper()
	if mine, theirs := c.git("rev-parse", "refs/staccato/meta/g2"), c.git("rev-parse", "refs/staccato-remote/origin/g2"); mine != theirs {
		c.t.Errorf("g2's metadata here is an edit:\n%s\norigin's is\n%s", c.git("cat-file", "blob", mine), c.git("cat-file", "blob", theirs))
	}
}

func TestRenameOutsideTheLineageThatIsSynced(t *testing.T) {
	a, b, bare, trunk := pair(t, "f1", "f2", "f3")
	a.git("checkout", "--quiet", "f2")
	a.st("rename", "g2")
	moveTrunk(t, bare, trunk, "trunk.txt")
	a.st("sync")
	b.git("checkout", "--quiet", trunk)
	b.st("new", "other")
	b.commit("other.txt", "other")

	b.st("sync")

	b.wantUnedited()
	b.wantParents(map[string]string{"f1": trunk, "g2": "f1", "f3": "g2", "other": trunk})
	if b.hasBranch("f2") || !b.hasBranch("g2") {
		t.Errorf("local branches:\n%s\nwant g2 in place of f2", b.git("branch"))
	}
	b.git("checkout", "--quiet", "f3")
	b.st("sync")
	if got, want := b.git("rev-parse", "g2"), a.git("rev-parse", "g2"); got != want {
		t.Errorf("g2 is at %s, want A's %s", got, want)
	}
}

func TestRenameOfABranchChangedOnBothSidesIsBlocked(t *testing.T) {
	_, b, _, trunk := renamedPair(t, func(a *clone) { a.commit("from-a.txt", "a") })
	b.git("checkout", "--quiet", "f2")
	b.commit("from-b.txt", "b")
	mine := b.git("rev-parse", "f2")

	out, err := b.try("sync")

	if err == nil {
		t.Errorf("sync exited 0:\n%s", out)
	}
	assertContains(t, out, "g2 was changed here and on origin")
	b.wantFollowed(trunk)
	if got := b.git("rev-parse", "g2"); got != mine {
		t.Errorf("g2 is at %s, want B's %s", got, mine)
	}
}

func TestRenameKeepsCommitsThatWereNotPushed(t *testing.T) {
	a, b, _, trunk := renamedPair(t, nil)
	b.git("checkout", "--quiet", "f2")
	b.commit("from-b.txt", "b")
	mine := b.git("rev-parse", "f2")

	b.st("sync")

	b.wantFollowed(trunk)
	if got := b.onRemote("g2"); got != mine {
		t.Errorf("g2 is at %s on the remote, want B's %s", got, mine)
	}
	a.st("sync")
	if got := a.git("rev-parse", "g2"); got != mine {
		t.Errorf("g2 in A is at %s, want B's %s", got, mine)
	}
}

func TestTwoRenamesReachACloneThatSawNeither(t *testing.T) {
	a, b, _, trunk := renamedPair(t, nil)
	a.st("rename", "h2")
	a.st("sync")
	b.git("checkout", "--quiet", "f3")

	b.st("sync")

	b.wantParents(map[string]string{"f1": trunk, "h2": "f1", "f3": "h2"})
	if b.hasBranch("f2") || b.hasBranch("g2") || !b.hasBranch("h2") {
		t.Errorf("local branches:\n%s\nwant h2 alone", b.git("branch"))
	}
}

func TestRenameOfABranchAnotherCloneNeverCheckedOut(t *testing.T) {
	a, _, bare, trunk := pair(t, "f1", "f2", "f3")
	b := cloneOf(t, bare)
	b.st("log")
	a.git("checkout", "--quiet", "f2")
	a.st("rename", "g2")
	a.st("sync")

	b.st("sync")

	b.wantParents(map[string]string{"f1": trunk, "g2": "f1", "f3": "g2"})
	if b.hasBranch("f2") || b.hasBranch("g2") {
		t.Errorf("sync made branches:\n%s", b.git("branch"))
	}
}

func TestRenameReachesAnotherClonesWorktree(t *testing.T) {
	_, b, _, trunk := renamedPair(t, nil)
	b.git("checkout", "--quiet", trunk)
	worktree := &clone{t, filepath.Join(t.TempDir(), "worktree")}
	b.git("worktree", "add", "--quiet", worktree.dir, "f2")

	out, _ := b.try("sync") // which cannot restack a branch another worktree has

	assertContains(t, out, "g2")
	b.wantFollowed(trunk)
	if got := worktree.git("symbolic-ref", "--short", "HEAD"); got != "g2" {
		t.Errorf("the worktree is on %s, want g2", got)
	}
}

func TestRenameReachesACloneThatHasBothBranches(t *testing.T) {
	a, b, _, trunk := renamedPair(t, nil)
	b.git("fetch", "--quiet")
	b.git("branch", "--quiet", "g2", "origin/g2")
	b.git("checkout", "--quiet", "f2")
	b.st("append", "mine")
	b.commit("mine.txt", "mine")
	b.git("checkout", "--quiet", "f2")
	a.git("push", "--quiet", "origin", "--delete", "f2") // as A is advised to

	out := b.st("sync")

	assertContains(t, out, "'f2' is called 'g2' now")
	b.wantParents(map[string]string{"f1": trunk, "g2": "f1", "f3": "g2", "mine": "g2"})
	if !b.hasBranch("f2") {
		t.Error("the git branch f2 is gone")
	}
	if got := b.git("symbolic-ref", "--short", "HEAD"); got != "f2" {
		t.Errorf("HEAD is on %s, want f2", got)
	}
	if b.onRemote("f2") != "" {
		t.Error("B pushed f2 again")
	}
	b.git("checkout", "--quiet", "g2")
	b.wantQuietSync()
}

func TestRenameLeavesWorkOnTheOldBranchWhereBothAreHere(t *testing.T) {
	_, b, _, _ := renamedPair(t, nil)
	b.git("fetch", "--quiet")
	b.git("branch", "--quiet", "g2", "origin/g2")
	b.git("checkout", "--quiet", "f2")
	b.commit("from-b.txt", "b")
	b.git("checkout", "--quiet", "f3")

	out := b.st("sync")

	assertContains(t, out, "'f2' was taken out of its stack in another clone")
	if got := b.parents()["f2"]; got != "f1" {
		t.Errorf("f2, which has work of B's own, is on %q, want f1", got)
	}
}

func TestRenameStillReachesAThirdCloneAfterASecondRestacked(t *testing.T) {
	a, b, bare, trunk := pair(t, "f1", "f2", "f3")
	third := cloneOf(t, bare)
	for _, name := range []string{"f1", "f2", "f3"} {
		third.git("checkout", "--quiet", name)
	}
	third.st("sync")
	a.git("checkout", "--quiet", "f2")
	a.st("rename", "g2")
	a.st("sync")
	moveTrunk(t, bare, trunk, "trunk.txt")
	b.git("checkout", "--quiet", "f3")
	b.st("sync")

	third.st("sync")

	third.wantFollowed(trunk)
}

func TestSyncDryRunOnlyTellsOfARename(t *testing.T) {
	_, b, _, _ := renamedPair(t, nil)
	b.git("checkout", "--quiet", "f3")

	out := b.st("sync", "--dry-run", "--json")

	assertContains(t, out, "'f2' was renamed to 'g2' in another clone")
	if !b.hasBranch("f2") || b.hasBranch("g2") {
		t.Errorf("a dry run renamed the branch:\n%s", b.git("branch"))
	}
	assertContains(t, b.st("sync", "--dry-run"), "'f2' was renamed to 'g2' in another clone")
	assertContains(t, b.st("sync", "--json"), `"from": "f2"`)
}

func TestRenameIsNotFollowedWhileARestackIsStopped(t *testing.T) {
	_, b, _, trunk := renamedPair(t, nil)
	b.git("checkout", "--quiet", "f3")
	worktree := &clone{t, filepath.Join(t.TempDir(), "worktree")}
	b.git("worktree", "add", "--quiet", "-b", "elsewhere", worktree.dir, trunk)
	b.git("checkout", "--quiet", trunk)
	b.commit("f1.txt", "conflicting")
	b.git("checkout", "--quiet", "f3")
	if out, err := b.try("restack"); err == nil {
		t.Fatalf("the restack did not stop:\n%s", out)
	}

	out, _ := worktree.try("sync")

	assertContains(t, out, "'f2' was renamed to 'g2' in another clone")
	assertContains(t, out, "stopped on a conflict")
	if !b.hasBranch("f2") {
		t.Error("f2 was renamed under the stopped restack")
	}
}

func TestABranchOfTheSameNameIsNotMistakenForTheRenamedOne(t *testing.T) {
	bare, trunk := newRemote(t)
	// D has an f2 of its own, and hears nothing of A's until it was renamed.
	d := cloneOf(t, bare)
	d.st("new", "f2")
	d.commit("own.txt", "own")
	own := d.git("rev-parse", "f2")
	a := cloneOf(t, bare)
	a.stack("f1", "f2", "f3")
	a.st("sync")
	a.git("checkout", "--quiet", "f2")
	a.st("rename", "g2")
	a.st("sync")
	a.git("push", "--quiet", "origin", "--delete", "f2")

	d.st("sync")

	if !d.hasBranch("f2") || d.git("rev-parse", "f2") != own {
		t.Errorf("D's own f2 was taken for the renamed one:\n%s", d.git("branch", "-v"))
	}
	d.wantParents(map[string]string{"f1": trunk, "g2": "f1", "f3": "g2", "f2": trunk})
}

func TestARenamedBranchThatIsPublishedAgainStays(t *testing.T) {
	_, b, _, _ := renamedPair(t, nil)
	// A clone with an earlier st publishes f2 again.
	b.git("push", "--quiet", "origin", "refs/staccato/meta/f2")
	b.git("checkout", "--quiet", "f3")

	b.st("sync")

	if got := b.parents()["f2"]; got != "f1" || !b.hasBranch("f2") {
		t.Errorf("f2 is on %q, want it left on f1", got)
	}
}

func TestANameUsedAgainIsNoLongerARename(t *testing.T) {
	a, b, _, trunk := renamedPair(t, nil)
	b.git("checkout", "--quiet", "f3")
	b.st("sync")
	// A deletes what is left of the old f2 and starts another.
	a.git("push", "--quiet", "origin", "--delete", "f2")
	a.git("checkout", "--quiet", trunk)
	a.st("new", "f2")
	a.commit("again.txt", "again")
	a.st("sync")
	a.git("checkout", "--quiet", "g2")
	a.st("sync")
	b.st("sync")
	b.git("checkout", "--quiet", "f2")
	b.st("log")
	// Detached in A, it stays in B.
	a.st("detach", "f2")
	a.st("sync")
	out := b.st("sync")

	assertContains(t, out, "'f2' was taken out of its stack in another clone")
	b.wantParents(map[string]string{"f1": trunk, "g2": "f1", "f3": "g2", "f2": trunk})
	if !b.hasBranch("f2") {
		t.Error("the new f2 was renamed to g2")
	}
}

func TestUnsafeEarlierNamesAreNotApplied(t *testing.T) {
	a, b, _, trunk := pair(t, "f1")
	many := strings.TrimSuffix(strings.Repeat(`"x",`, 1000), ",")
	for _, names := range []string{`"--upload-pack=x"`, `"a..b"`, many} {
		doc := `{"format":1,"parent":"` + trunk + `","base":"` + a.git("rev-parse", trunk) + `","trunk":"` + trunk + `","renamed_from":[` + names + `]}`
		oid := a.gitIn(doc, "hash-object", "-w", "--stdin")
		a.git("push", "--quiet", "--force", "origin", oid+":refs/staccato/meta/g1", "f1:refs/heads/g1")
		b.git("fetch", "--quiet")

		out := b.st("log")

		assertContains(t, out, "the stack metadata of 'g1' on origin")
		if _, applied := b.parents()["g1"]; applied {
			t.Errorf("metadata with the earlier names %.40s was applied", names)
		}
	}
}

func TestRenameBeforeItWasPublishedIsNotRecorded(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2", "f3")
	a.git("checkout", "--quiet", "f2")
	a.st("rename", "g2")
	a.st("sync")

	oid := a.remoteMeta()["g2"]
	if doc := a.git("cat-file", "blob", oid); strings.Contains(doc, "renamed_from") {
		t.Errorf("no other clone knew f2, but the metadata has it:\n%s", doc)
	}
	a.wantFollowed(trunk)
}

func TestRenameThatGitRefusesInAnotherCloneIsTold(t *testing.T) {
	_, b, _, _ := renamedPair(t, nil)
	b.git("branch", "g2/in-the-way")
	b.git("checkout", "--quiet", "f3")

	out, _ := b.try("sync")

	assertContains(t, out, "'f2' was renamed to 'g2' in another clone, but not here: error: 'refs/heads/g2/in-the-way' exists")
	if !b.hasBranch("f2") {
		t.Error("f2 is gone")
	}
	b.git("branch", "-D", "g2/in-the-way")
	b.st("sync")
	if b.hasBranch("f2") || !b.hasBranch("g2") {
		t.Errorf("a later sync did not follow:\n%s", b.git("branch"))
	}
}

func TestRenameToTheNameOfATagInAnotherCloneStopsItsSync(t *testing.T) {
	_, b, _, trunk := renamedPair(t, nil)
	b.git("tag", "g2", trunk)
	b.git("checkout", "--quiet", "f2")
	b.commit("from-b.txt", "b")
	mine := b.git("rev-parse", "f2")
	meta := b.remoteMeta()["g2"]

	out, err := b.try("sync")

	if err == nil {
		t.Errorf("sync exited 0:\n%s", out)
	}
	assertContains(t, out, "'f2' was renamed to 'g2' in another clone, but there is a tag 'g2' here")
	if !b.hasBranch("f2") || b.git("rev-parse", "refs/heads/f2") != mine {
		t.Errorf("f2 and its unpushed work are gone:\n%s", b.git("branch", "-v"))
	}
	if b.hasBranch("g2") {
		t.Error("g2 was made beside the tag")
	}
	if got := b.remoteMeta()["g2"]; got != meta {
		t.Errorf("g2's metadata on the remote went from %s to %q", meta, got)
	}

	b.git("tag", "-d", "g2")
	b.st("sync")
	b.wantFollowed(trunk)
	if got := b.git("rev-parse", "g2"); got != mine {
		t.Errorf("g2 is at %s, want B's %s", got, mine)
	}
}

func TestRenameThatCannotBeRecordedCanBeTriedAgainWherePublished(t *testing.T) {
	a, _, _, trunk := pair(t, "f1", "f2", "f3")
	a.git("checkout", "--quiet", "f2")
	a.st("log")
	stack := filepath.Join(a.dir, ".git", "stack")
	file := filepath.Join(stack, "graph.json")
	before := a.state()
	meta := func() string { return a.git("for-each-ref", "refs/staccato", "refs/staccato-remote") }
	synced := func() string {
		data, err := os.ReadFile(filepath.Join(stack, "synced.json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	metaBefore, syncedBefore := meta(), synced()
	if err := os.Chmod(file, 0o444); err != nil {
		t.Fatal(err)
	}

	out, err := a.try("rename", "g2")

	if err == nil {
		t.Skip("the file could be written all the same, as root can")
	}
	assertContains(t, out, "failed to save graph")
	if got := meta(); got != metaBefore {
		t.Errorf("metadata:\n%s\nwant:\n%s", got, metaBefore)
	}
	if got := synced(); got != syncedBefore {
		t.Errorf("synced.json:\n%s\nwant:\n%s", got, syncedBefore)
	}
	a.wantUnchanged(before)

	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	a.st("rename", "g2")
	a.st("sync")
	a.wantFollowed(trunk)
}
