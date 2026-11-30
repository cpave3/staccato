package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cpave3/staccato/pkg/graph"
)

const metaRefspec = "+refs/staccato/meta/*:refs/staccato-remote/origin/*"

// wantUntouched checks that st left nothing of published stacks in the clone.
func (c *clone) wantUntouched() {
	c.t.Helper()
	if refs := c.git("for-each-ref", "refs/staccato/meta", "refs/staccato-remote"); refs != "" {
		c.t.Errorf("metadata refs in a local clone:\n%s", refs)
	}
	if specs := c.git("config", "--get-all", "remote.origin.fetch"); specs != "+refs/heads/*:refs/remotes/origin/*" {
		c.t.Errorf("fetch refspecs = %q, want git's own", specs)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".git", "stack", "synced.json")); err == nil {
		c.t.Error("a local clone recorded what origin has")
	}
}

func wantNoMention(t *testing.T, out, what string) {
	t.Helper()
	if strings.Contains(out, what) {
		t.Errorf("output mentions %q:\n%s", what, out)
	}
}

func TestStacksStayInTheirCloneByDefault(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	published := a.remoteMeta()
	c := localCloneOf(t, bare)

	out := c.st("log")
	c.stack("mine1", "mine2", "mine3")
	out += c.st("sync")
	out += c.st("detach", "mine2")
	out += c.st("restack") + c.st("sync")

	wantNoMention(t, out, "Note:")
	c.wantUntouched()
	c.wantParents(map[string]string{"mine1": trunk, "mine3": "mine1"})
	if got := a.remoteMeta(); !maps.Equal(got, published) {
		t.Errorf("origin's metadata = %v, want %v", got, published)
	}
	for _, name := range []string{"mine1", "mine2", "mine3"} {
		if c.onRemote(name) == "" {
			t.Errorf("%s was not pushed", name)
		}
	}
}

func TestExistingStacksStayInTheirCloneByDefault(t *testing.T) {
	bare, trunk := newRemote(t)
	c := localCloneOf(t, bare)
	c.git("checkout", "--quiet", "-b", "f1")
	c.commit("f1.txt", "f1")
	c.localGraph(trunk, "f1<"+trunk)

	c.st("log")
	c.st("sync")

	c.wantUntouched()
	if got := c.remoteMeta(); len(got) != 0 {
		t.Errorf("origin's metadata = %v, want none", got)
	}
}

func TestALocalCloneDoesNotCreateBranchesFromOrigin(t *testing.T) {
	bare, _ := newRemote(t)
	c := localCloneOf(t, bare)
	c.stack("f1", "f2")
	c.st("sync")
	c.git("checkout", "--quiet", "f1")
	c.git("branch", "--quiet", "-D", "f2")

	c.try("restack", "--to-current")

	c.gitFails("rev-parse", "--verify", "-q", "refs/heads/f2")
}

func TestPRMakeInALocalClonePushesOnlyTheBranch(t *testing.T) {
	_, bare, _ := looseStack(t)
	c := localCloneOf(t, bare)
	c.stack("f1", "f2")
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	out := c.st("pr", "make", "--title", "x", "--description", "y")

	wantNoMention(t, out, "metadata")
	wantNoMention(t, out, "no stack on origin")
	c.wantUntouched()
	if len(c.remoteMeta()) != 0 || c.onRemote("f2") == "" {
		t.Errorf("origin has f2 at %q with metadata %v, want the branch alone", c.onRemote("f2"), c.remoteMeta())
	}
}

func TestGraphRepairFromPRsNeedsPublishing(t *testing.T) {
	_, bare, _ := looseStack(t, "f1", "f2")
	c := localCloneOf(t, bare)

	out, err := c.try("graph", "repair", "--from-prs")

	if err == nil {
		t.Fatalf("it ran:\n%s", out)
	}
	assertContains(t, out, "st graph publish")
	c.wantUntouched()
}

func TestGraphPublishSharesTheStackACloneHas(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1")
	a.st("sync")
	c := localCloneOf(t, bare)
	c.stack("g1", "g2")
	c.st("sync")
	assertContains(t, c.st("graph", "which"), "not published")

	c.st("graph", "publish")

	want := map[string]string{"f1": trunk, "g1": trunk, "g2": "g1"}
	c.wantParents(want)
	wantNoMention(t, c.st("graph", "which"), "not published")
	c.st("sync")
	cloneOf(t, bare).wantParents(want)
}

func TestGraphPublishOff(t *testing.T) {
	bare, trunk := newRemote(t)
	c := cloneOf(t, bare)
	c.stack("f1", "f2", "f3")
	c.st("sync")
	published := c.remoteMeta()

	c.st("graph", "publish", "--off")
	c.st("detach", "f2")
	c.st("append", "f4")
	c.commit("f4.txt", "f4")
	c.st("sync")

	if got := c.remoteMeta(); !maps.Equal(got, published) {
		t.Errorf("origin's metadata = %v, want it as it was, %v", got, published)
	}
	if specs := c.git("config", "--get-all", "remote.origin.fetch"); strings.Contains(specs, metaRefspec) {
		t.Errorf("fetch refspecs = %q, want no metadata", specs)
	}
	assertContains(t, c.st("graph", "which"), "not published")

	// Turned on again, what was done meanwhile is published.
	c.st("graph", "publish")
	c.st("sync")

	want := map[string]string{"f1": trunk, "f3": "f1", "f4": "f3"}
	c.wantParents(want)
	cloneOf(t, bare).wantParents(want)
}

func TestEditsOfASharedGraphMadeWhileOffArePublished(t *testing.T) {
	for _, published := range []bool{true, false} {
		bare, trunk := newRemote(t)
		c := localCloneOf(t, bare)
		c.stack("f1")
		if published {
			c.st("graph", "publish")
			c.st("sync")
			c.st("graph", "share")
		} else {
			// Nothing of it is on origin.
			c.st("graph", "share")
			c.st("graph", "publish")
		}

		c.st("graph", "publish", "--off")
		c.st("detach", "f1")
		c.git("checkout", "--quiet", trunk)
		c.stack("g1")
		c.st("graph", "publish")
		c.st("sync")

		want := map[string]string{"g1": trunk}
		c.wantParents(want)
		cloneOf(t, bare).wantParents(want)
	}
}

func TestADetachOfAnInheritedBranchMadeWhileOffIsPublished(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	c := localCloneOf(t, bare)

	c.st("graph", "publish")
	c.st("graph", "publish", "--off")
	c.st("detach", "f2")
	c.st("graph", "publish")
	c.st("sync")

	want := map[string]string{"f1": trunk}
	c.wantParents(want)
	cloneOf(t, bare).wantParents(want)
}

func TestARestackMadeWhileOffIsPublished(t *testing.T) {
	bare, trunk := newRemote(t)
	c := cloneOf(t, bare)
	c.stack("f1", "f2")
	c.st("sync")

	// Off by any means, not only by the command.
	c.git("config", "staccato.publish", "false")
	moveTrunk(t, bare, trunk, "trunk.txt")
	c.st("sync")
	c.git("config", "staccato.publish", "true")
	c.st("sync")

	for name, parent := range map[string]string{"f1": trunk, "f2": "f1"} {
		doc := c.git("cat-file", "blob", c.remoteMeta()[name])
		if base := c.onRemote(parent); !strings.Contains(doc, base) {
			t.Errorf("origin's metadata of %s is %s, want its base to be %s at %s", name, doc, parent, base)
		}
	}
}

func TestGraphPublishGlobalCoversNewClones(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1")
	a.st("sync")
	private := localCloneOf(t, bare)
	private.st("graph", "publish", "--off")

	a.st("graph", "publish", "--global")

	localCloneOf(t, bare).wantParents(map[string]string{"f1": trunk})
	// A clone's own setting counts for more.
	out := private.st("graph", "publish", "--global")
	assertContains(t, out, "st graph publish'")
	private.wantParents(map[string]string{})
	private.wantUntouched()

	private.st("graph", "publish", "--global", "--off")
	fresh := localCloneOf(t, bare)
	fresh.wantParents(map[string]string{})
	fresh.wantUntouched()
}

func TestGraphPublishOutsideARepository(t *testing.T) {
	newRemote(t) // for a global configuration of its own
	c := &clone{t, t.TempDir()}

	if out, err := c.try("graph", "publish"); err == nil || !strings.Contains(out, "not a git repository") {
		t.Errorf("without --global: %v\n%s", err, out)
	}
	c.st("graph", "publish", "--global")

	if got := c.git("config", "--global", "staccato.publish"); got != "true" {
		t.Errorf("staccato.publish = %q", got)
	}
}

// The refspec of an earlier 'st graph share' fetches everything under
// refs/staccato, other clones' metadata included.
func TestLegacyRefspecInALocalClone(t *testing.T) {
	bare, trunk := newRemote(t)
	a := cloneOf(t, bare)
	a.stack("f1", "f2")
	a.st("sync")
	c := localCloneOf(t, bare)
	c.git("config", "--add", "remote.origin.fetch", "+refs/staccato/*:refs/staccato/*")
	c.git("fetch", "--quiet")
	c.stack("mine")
	c.st("sync")
	c.wantParents(map[string]string{"mine": trunk})

	// Their metadata changes while this clone is not looking.
	a.st("move", "--onto", trunk)
	a.st("sync")
	c.st("graph", "publish")
	c.st("sync")

	want := map[string]string{"f1": trunk, "f2": trunk, "mine": trunk}
	c.wantParents(want)
	cloneOf(t, bare).wantParents(want)
}

func TestGraphLocalStopsFetchingWhatAnEarlierShareDid(t *testing.T) {
	bare, trunk := newRemote(t)
	c := localCloneOf(t, bare)
	c.git("checkout", "--quiet", "-b", "f1")
	c.commit("f1.txt", "f1")
	c.localGraph(trunk, "f1<"+trunk)
	c.st("graph", "share")
	c.git("config", "--unset-all", "--fixed-value", "remote.origin.fetch", "+"+graph.SharedGraphRefPrefix+"*:"+graph.SharedGraphRefPrefix+"*")
	c.git("config", "--add", "remote.origin.fetch", "+refs/staccato/*:refs/staccato/*")

	c.st("graph", "local")

	c.wantUntouched()
}
