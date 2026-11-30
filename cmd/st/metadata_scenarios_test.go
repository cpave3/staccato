package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cpave3/staccato/pkg/graph"
)

// ---------------------------------------------------------------------------
// One person, several checkouts: sequences found by scenario testing.
// ---------------------------------------------------------------------------

// onRemote is the commit origin has for a branch, or "".
func (c *clone) onRemote(branch string) string {
	c.t.Helper()
	sha, _, _ := strings.Cut(c.git("ls-remote", "origin", "refs/heads/"+branch), "\t")
	return sha
}

// pair is two clones that both have the same published stack checked out.
func pair(t *testing.T, names ...string) (a, b *clone, bare, trunk string) {
	t.Helper()
	bare, trunk = newRemote(t)
	a = cloneOf(t, bare)
	a.stack(names...)
	a.st("sync")
	b = cloneOf(t, bare)
	for _, name := range names {
		b.git("checkout", "--quiet", name)
	}
	b.st("sync")
	return a, b, bare, trunk
}

// moveTrunk adds a commit to the trunk on the remote.
func moveTrunk(t *testing.T, bare, trunk, file string) {
	t.Helper()
	m := cloneOf(t, bare)
	m.commit(file, "moved")
	m.git("push", "--quiet", "origin", trunk)
}

func TestSyncFromAMergedBranchLeavesOtherBranchesOnOriginAlone(t *testing.T) {
	a, b, bare, trunk := pair(t, "f1", "f2")
	// f2 moves to the trunk and is worked on in A; B has the old f2.
	a.st("move", "--onto", trunk)
	a.commit("from-a.txt", "a")
	a.st("sync")
	mergeOnRemote(t, bare, trunk, "f1")
	a.st("sync")
	published := a.onRemote("f2")

	b.git("checkout", "--quiet", "f1")
	b.st("sync")

	if got := b.onRemote("f2"); got != published {
		t.Errorf("B's sync from the merged f1 moved f2 on the remote to %s, from A's %s", got, published)
	}
	if b.onRemote("f1") != "" {
		t.Error("B's sync pushed the merged f1 back")
	}
}

func TestMetadataIsNotPublishedBeforeTheBranchesBelow(t *testing.T) {
	a, b, bare, trunk := pair(t, "f1", "f2", "f3")
	a.git("checkout", "--quiet", "f2")
	a.st("insert", "mid")
	a.git("checkout", "--quiet", "f3")
	a.st("move", "--onto", "f1")
	out := a.st("sync")

	// mid is not in f3's lineage, so it is not on origin, and f2 cannot be
	// placed on it there.
	assertContains(t, out, "'f2' is stacked on 'mid'")
	if a.onRemote("mid") != "" {
		t.Fatal("mid was pushed")
	}
	cloneOf(t, bare).wantParents(map[string]string{"f1": trunk, "f2": "f1", "f3": "f1"})

	a.git("checkout", "--quiet", "f2")
	a.st("sync")
	want := map[string]string{"f1": trunk, "mid": "f1", "f2": "mid", "f3": "f1"}
	cloneOf(t, bare).wantParents(want)
	b.st("sync")
	b.wantParents(want)
}

func TestMetadataThatCannotBePlacedIsNotOverwritten(t *testing.T) {
	a, b, _, trunk := pair(t, "f1", "f2")
	// Origin says f2 is on a branch nobody else has, as an earlier st could.
	doc := `{"format":1,"parent":"mid","base":"` + a.git("rev-parse", "f1") + `","trunk":"` + trunk + `"}`
	oid := a.gitIn(doc, "hash-object", "-w", "--stdin")
	a.git("push", "--quiet", "--force", "origin", oid+":refs/staccato/meta/f2")

	b.git("fetch", "--quiet")
	assertContains(t, b.st("log"), "'f2' was not moved onto 'mid'")
	b.commit("more.txt", "more")
	b.git("checkout", "--quiet", "f1")
	b.commit("f1-more.txt", "more") // so that f2's base changes too
	b.git("checkout", "--quiet", "f2")
	b.st("restack")
	b.st("sync")

	if got := b.remoteMeta()["f2"]; got != oid {
		t.Error("f2's metadata on the remote was replaced by B's, which never edited it")
	}
	if b.onRemote("f2") != b.git("rev-parse", "f2") {
		t.Error("f2 itself was not pushed")
	}
	b.wantParents(map[string]string{"f1": trunk, "f2": "f1"})
}

func TestABranchRewrittenElsewhereBeforeAnyMetadataWasPublished(t *testing.T) {
	testRewrittenByAnEarlierSt(t, "log")
}

func TestABranchWithMetadataRewrittenByAnEarlierSt(t *testing.T) {
	testRewrittenByAnEarlierSt(t, "sync")
}

// testRewrittenByAnEarlierSt has another machine, whose st publishes no
// metadata, rewrite a stack after this one ran the given command.
func testRewrittenByAnEarlierSt(t *testing.T, first string) {
	bare, trunk := newRemote(t)
	// Two machines with the same stack, as an earlier st left it on both.
	a := cloneOf(t, bare)
	a.git("checkout", "--quiet", "-b", "f1")
	a.commit("f1.txt", "f1")
	a.git("checkout", "--quiet", "-b", "f2")
	a.commit("f2.txt", "f2")
	a.git("push", "--quiet", "origin", "f1", "f2")
	b := cloneOf(t, bare)
	b.git("checkout", "--quiet", "f1")
	b.git("checkout", "--quiet", "f2")
	graph := `{"version":1,"root":"` + trunk + `","branches":{
		"f1":{"name":"f1","parent":"` + trunk + `","base_sha":"` + a.git("rev-parse", trunk) + `","head_sha":"` + a.git("rev-parse", "f1") + `"},
		"f2":{"name":"f2","parent":"f1","base_sha":"` + a.git("rev-parse", "f1") + `","head_sha":"` + a.git("rev-parse", "f2") + `"}}}`
	b.graphFile(graph)
	b.st(first)
	// A amends f1 and restacks f2 with the earlier st, then pushes.
	a.git("checkout", "--quiet", "f1")
	a.commit("f1.txt", "f1 amended")
	old := a.git("rev-parse", "HEAD~1")
	a.git("reset", "--quiet", "--soft", "HEAD~2")
	a.git("commit", "--quiet", "-m", "f1 again")
	a.git("rebase", "--quiet", "--onto", "f1", old, "f2")
	a.git("push", "--quiet", "--force", "origin", "f1", "f2")

	b.st("sync")

	for _, name := range []string{"f1", "f2"} {
		if got := b.git("rev-parse", name); got != a.git("rev-parse", name) {
			t.Errorf("%s in B is %s, want A's", name, got)
		}
	}
	if got := b.git("log", "--format=%s", "f1..f2"); got != "change f2.txt" {
		t.Errorf("f2 carries %q on top of f1", got)
	}
	// And it goes on working.
	moveTrunk(t, bare, trunk, "trunk.txt")
	b.st("sync")
	if got := b.git("log", "--format=%s", "f1..f2"); got != "change f2.txt" {
		t.Errorf("after a restack f2 carries %q on top of f1", got)
	}
}

func TestReconcilingByRebaseIsRememberedAfterARestack(t *testing.T) {
	a, b, bare, trunk := pair(t, "f1", "f2")
	a.git("checkout", "--quiet", "f1")
	a.commit("from-a.txt", "a")
	a.git("checkout", "--quiet", "f2")
	a.st("sync")
	b.git("checkout", "--quiet", "f1")
	b.commit("from-b.txt", "b")
	b.git("checkout", "--quiet", "f2")
	if _, err := b.try("sync"); err == nil {
		t.Fatal("f1 was changed on both sides, but sync exited 0")
	}

	b.git("checkout", "--quiet", "f1")
	b.git("rebase", "--quiet", "origin/f1")
	moveTrunk(t, bare, trunk, "trunk.txt")
	b.git("checkout", "--quiet", trunk)
	b.git("pull", "--quiet", "--ff-only")
	b.git("checkout", "--quiet", "f2")
	b.st("restack")
	b.st("sync")

	for _, file := range []string{"from-a.txt", "from-b.txt", "trunk.txt", "f2.txt"} {
		b.git("cat-file", "-e", "origin/f2:"+file)
	}
}

func TestReconcilingByAMergeWithConflictsIsRemembered(t *testing.T) {
	a, b, _, _ := pair(t, "f1")
	a.commit("f1.txt", "from a")
	a.st("sync")
	b.commit("f1.txt", "from b")
	if _, err := b.try("sync"); err == nil {
		t.Fatal("f1 was changed on both sides, but sync exited 0")
	}

	b.gitFails("merge", "origin/f1")
	b.commit("f1.txt", "from both")
	// The restack flattens the merge and meets the conflict again.
	for i := 0; i < 3; i++ {
		if _, err := b.try("sync"); err == nil {
			break
		}
		for strings.Contains(b.git("status"), "rebase in progress") {
			b.write("f1.txt", "from both")
			b.git("add", ".")
			b.try("continue")
		}
	}

	if got := b.onRemote("f1"); got != b.git("rev-parse", "f1") {
		t.Errorf("f1 could not be published: the remote has %s", got)
	}
	if got := b.git("show", "origin/f1:f1.txt"); got != "from both" {
		t.Errorf("f1.txt on the remote = %q", got)
	}
}

func TestRestackDoesNotBringBackAMergedBranch(t *testing.T) {
	bare, trunk := newRemote(t)
	c := cloneOf(t, bare)
	c.git("checkout", "--quiet", "-b", "old")
	c.commit("old.txt", "old")
	c.git("push", "--quiet", "origin", "old")
	c.git("checkout", "--quiet", "-b", "child")
	c.commit("child.txt", "child")
	// An earlier st's graph, whose 'old' was merged and deleted long ago. Only
	// the tracking ref is left of it.
	c.localGraph(trunk, "old<"+trunk, "child<old")
	mergeOnRemote(t, bare, trunk, "old")
	c.git("fetch", "--quiet", "origin", trunk)
	c.git("branch", "--quiet", "-D", "old")

	out, err := c.try("restack")

	if err == nil {
		t.Errorf("restack succeeded without the branch below:\n%s", out)
	}
	assertContains(t, out, "'old' is not in this clone")
	if got := c.git("for-each-ref", "refs/heads/old"); got != "" {
		t.Errorf("restack recreated the merged branch: %s", got)
	}
	// What the message says to do works.
	c.st("detach", "old")
	c.st("sync")
	c.wantParents(map[string]string{"child": trunk})
	if c.onRemote("old") != "" {
		t.Error("the merged branch is back on the remote")
	}
}

// squashOnRemote merges branch into trunk as one new commit and deletes it, as
// GitHub's squash merge does.
func squashOnRemote(t *testing.T, bare, trunk, branch string) {
	t.Helper()
	m := cloneOf(t, bare)
	m.git("merge", "--quiet", "--squash", "origin/"+branch)
	m.git("commit", "--quiet", "-m", "squash "+branch)
	m.git("push", "--quiet", "origin", trunk, ":"+branch)
}

func TestABranchAmendedElsewhereAndMergedLeavesAnIdleClone(t *testing.T) {
	for _, on := range []string{"f1", "f2", "f3", "trunk"} {
		a, b, bare, trunk := pair(t, "f1", "f2", "f3")
		squashOnRemote(t, bare, trunk, "f1")
		a.git("checkout", "--quiet", "f3")
		a.st("sync")
		a.git("checkout", "--quiet", "f2")
		a.commit("f2.txt", "f2 as reviewed")
		a.git("checkout", "--quiet", "f3")
		a.st("sync")
		squashOnRemote(t, bare, trunk, "f2")
		a.st("sync")
		published := a.onRemote("f3")

		at := on
		if on == "trunk" {
			at = trunk
		}
		b.git("checkout", "--quiet", at)
		out := b.st("sync")

		assertContains(t, out, "'f2' was merged or deleted on origin")
		b.wantParents(map[string]string{"f3": trunk})
		b.git("checkout", "--quiet", trunk)
		b.st("sync")
		b.wantParents(map[string]string{"f3": trunk})
		if got := b.onRemote("f3"); got != published {
			t.Errorf("on %s: f3 on the remote is %s, want A's %s", on, got, published)
		}
		for _, gone := range []string{"f1", "f2"} {
			if b.onRemote(gone) != "" {
				t.Errorf("on %s: the merged %s is back on the remote", on, gone)
			}
			if got := b.git("for-each-ref", "refs/staccato/meta/"+gone); got != "" {
				t.Errorf("on %s: %s's metadata is still here: %s", on, gone, got)
			}
		}
		// Its commits are not st's to delete.
		b.git("rev-parse", "--verify", "refs/heads/f2")
	}
}

func TestABranchMergedElsewhereWithUnpublishedWorkStays(t *testing.T) {
	a, b, bare, trunk := pair(t, "f1", "f2")
	b.git("checkout", "--quiet", "f1")
	b.commit("mine.txt", "mine")
	squashOnRemote(t, bare, trunk, "f1")
	a.st("sync")

	b.git("checkout", "--quiet", "f2")
	for range 2 {
		assertContains(t, b.st("sync"), "'f1' was taken out of its stack in another clone")
	}
	if _, in := b.parents()["f1"]; !in {
		t.Error("f1 has work of B's own, but was taken out of its stack")
	}
}

// earlierSt rewrites the clone's graph.json the way an earlier st's command
// would, which knows nothing of metadata.
func (c *clone) earlierSt(edit func(branches map[string]*graph.Branch)) {
	c.t.Helper()
	path := filepath.Join(c.dir, ".git", "stack", "graph.json")
	g, err := graph.LoadGraph(path)
	if err != nil {
		c.t.Fatal(err)
	}
	edit(g.Branches)
	if err := g.Save(path); err != nil {
		c.t.Fatal(err)
	}
}

func TestADetachByAnEarlierStIsPublished(t *testing.T) {
	a, b, _, trunk := pair(t, "f1", "f2", "f3")
	b.st("log")
	b.earlierSt(func(branches map[string]*graph.Branch) {
		delete(branches, "f1")
		branches["f2"].Parent = trunk
	})

	assertContains(t, b.st("log"), "'f1' was taken out of its stack by an earlier st")
	want := map[string]string{"f2": trunk, "f3": "f2"}
	b.wantParents(want)
	b.st("sync")
	b.st("log")
	b.wantParents(want)
	if _, still := b.remoteMeta()["f1"]; still {
		t.Error("f1's metadata is still on the remote")
	}
	// A has f1, so there it stays in the stack.
	a.st("sync")
	a.wantParents(map[string]string{"f1": trunk, "f2": trunk, "f3": "f2"})
}

func TestALostGraphFileIsNotADetach(t *testing.T) {
	a, _, _, trunk := pair(t, "f1", "f2")
	want := map[string]string{"f1": trunk, "f2": "f1"}
	a.git("checkout", "--quiet", trunk)
	a.st("log")
	for _, content := range []string{"", `{"version":1,"root`} { // as while it is being written
		a.graphFile(content)
		a.st("log")
		a.wantParents(want)
	}
	if err := os.Remove(filepath.Join(a.dir, ".git", "stack", "graph.json")); err != nil {
		t.Fatal(err)
	}

	a.st("log")

	a.wantParents(want)
	// Nor is a branch st was stopped in the middle of adding.
	a.st("new", "f9")
	a.earlierSt(func(branches map[string]*graph.Branch) { delete(branches, "f9") })
	a.st("log")
	a.wantParents(map[string]string{"f1": trunk, "f2": "f1", "f9": trunk})
}

func TestADetachIsNotUndoneByACloneThatOnlyRestacked(t *testing.T) {
	a, b, bare, trunk := pair(t, "f1", "f2", "f3")
	a.st("detach", "f2")
	a.st("sync")
	// B restacks before it hears of it, which changes f3's base but not its place.
	b.git("checkout", "--quiet", "f2")
	b.commit("from-b.txt", "b")
	b.git("checkout", "--quiet", "f3")
	b.st("restack")
	b.st("sync")

	if _, back := b.remoteMeta()["f2"]; back {
		t.Error("B's sync put the detached f2 back")
	}
	a.git("checkout", "--quiet", trunk)
	a.st("sync")
	a.wantParents(map[string]string{"f1": trunk, "f3": "f1"})
	cloneOf(t, bare).wantParents(map[string]string{"f1": trunk, "f3": "f1"})
}

func TestADetachIsNotUndoneByAnEarlierStsDetachBelowIt(t *testing.T) {
	a, b, _, trunk := pair(t, "f1", "f2", "f3")
	a.st("detach", "f2")
	a.st("sync")
	b.git("checkout", "--quiet", "f3")
	b.st("sync")
	b.st("log")
	b.earlierSt(func(branches map[string]*graph.Branch) {
		delete(branches, "f1")
		branches["f2"].Parent = trunk
		branches["f3"].Parent = trunk
	})
	b.git("checkout", "--quiet", trunk)
	b.st("sync")

	if _, back := b.remoteMeta()["f2"]; back {
		t.Error("B's sync put the detached f2 back")
	}
}

func TestADetachedBranchThatComesBackIsAnnounced(t *testing.T) {
	a, b, _, trunk := pair(t, "f1")
	a.st("detach", "f1")
	a.git("checkout", "--quiet", trunk)
	a.st("sync")
	a.st("log")
	b.st("sync")
	b.st("append", "f2")
	b.commit("f2.txt", "f2")
	b.st("sync")

	out := a.st("sync")

	assertContains(t, out, "'f1' is back in the stack, on '"+trunk+"'")
	a.wantParents(map[string]string{"f1": trunk, "f2": "f1"})
	if out := a.st("sync"); strings.Contains(out, "is back") {
		t.Errorf("announced twice:\n%s", out)
	}
}

func TestSyncSaysWhyABranchIsBlockedWhenTheRestackFailsToo(t *testing.T) {
	a, b, _, _ := pair(t, "f1", "f2")
	a.commit("more.txt", "more")
	a.st("sync")
	b.git("checkout", "--quiet", "f2")
	b.write("f1.txt", "uncommitted, in a file f1 has too")

	out, err := b.try("sync")

	if err == nil {
		t.Errorf("sync exited 0:\n%s", out)
	}
	assertContains(t, out, "origin has a newer f2, but it is checked out with uncommitted changes")
	if strings.Contains(out, "Sync complete") {
		t.Errorf("a failed sync says it is complete:\n%s", out)
	}
	if got := b.git("rev-parse", "--abbrev-ref", "HEAD"); got != "f2" {
		t.Errorf("sync left HEAD on %s", got)
	}
	if got := b.git("diff", "--name-only"); got != "f1.txt" {
		t.Errorf("uncommitted changes = %q, want f1.txt", got)
	}
	out, _ = b.try("sync", "--json")
	assertContains(t, out, `"branch": "f2"`)
}

func TestSyncJSONHasTheNotices(t *testing.T) {
	a, b, _, _ := pair(t, "f1", "f2", "f3")
	notices := func(c *clone) string {
		t.Helper()
		cmd := exec.Command(stBinary, "sync", "--json")
		cmd.Dir = c.dir
		setCoverEnv(cmd)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("st sync --json: %v\n%s", err, out)
		}
		var report struct {
			Notices []string `json:"notices"`
		}
		if err := json.Unmarshal(out, &report); err != nil || report.Notices == nil {
			t.Fatalf("report %s: %v", out, err)
		}
		return strings.Join(report.Notices, "\n")
	}
	if got := notices(a); got != "" {
		t.Errorf("notices = %q, want none", got)
	}

	a.git("checkout", "--quiet", "f2")
	a.st("insert", "mid")
	a.git("checkout", "--quiet", "f3")
	a.st("move", "--onto", "f1")
	assertContains(t, notices(a), "'f2' is stacked on 'mid'")

	a.st("detach", "f3")
	a.git("checkout", "--quiet", "f2")
	a.st("sync")
	assertContains(t, notices(b), "'f3' was taken out of its stack in another clone")
}
