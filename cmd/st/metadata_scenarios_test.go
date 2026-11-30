package main

import (
	"strings"
	"testing"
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
