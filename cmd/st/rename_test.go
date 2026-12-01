package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/cpave3/staccato/pkg/graph"
)

// renameStack is a clone, without an origin to speak of, of the stack
// trunk <- a <- b <- c, with d on b as well. It stands on b.
func renameStack(t *testing.T) (*clone, string) {
	t.Helper()
	bare, trunk := newRemote(t)
	c := localCloneOf(t, bare)
	c.stack("a", "b", "c")
	c.git("checkout", "--quiet", "b")
	c.st("append", "d")
	c.commit("d.txt", "d")
	c.git("checkout", "--quiet", "b")
	return c, trunk
}

// stackState is a clone's branches, here and on origin, with their commits,
// and its graph.
type stackState struct {
	refs  string
	graph map[string]graph.Branch
}

func (c *clone) state() stackState {
	c.t.Helper()
	s := stackState{
		refs:  c.git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/remotes"),
		graph: map[string]graph.Branch{},
	}
	for name, b := range loadGraphInDir(c.t, c.dir).Branches {
		s.graph[name] = *b
	}
	return s
}

// wantRenamed checks that the only change from before is that old, with its
// automatic backups, is now called new.
func (c *clone) wantRenamed(before stackState, old, new string) {
	c.t.Helper()
	after := c.state()
	want := map[string]graph.Branch{}
	for name, b := range before.graph {
		if name == old {
			name, b.Name = new, new
		}
		if b.Parent == old {
			b.Parent = new
		}
		want[name] = b
	}
	if !maps.Equal(after.graph, want) {
		c.t.Errorf("graph = %v\nwant    %v", after.graph, want)
	}
	lines := strings.Split(strings.NewReplacer(
		"refs/heads/"+old+" ", "refs/heads/"+new+" ",
		"refs/heads/backup/auto/"+old+"/", "refs/heads/backup/auto/"+new+"/",
	).Replace(before.refs), "\n")
	sort.Strings(lines)
	got := strings.Split(after.refs, "\n")
	sort.Strings(got)
	if !slices.Equal(got, lines) {
		c.t.Errorf("branches:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(lines, "\n"))
	}
}

// wantUnchanged checks that branches and graph are what they were.
func (c *clone) wantUnchanged(before stackState) {
	c.t.Helper()
	after := c.state()
	if after.refs != before.refs {
		c.t.Errorf("branches:\n%s\nwant:\n%s", after.refs, before.refs)
	}
	if !maps.Equal(after.graph, before.graph) {
		c.t.Errorf("graph = %v\nwant    %v", after.graph, before.graph)
	}
}

// withoutBackups leaves the automatic backups of a restack out of refs.
func withoutBackups(refs string) string {
	return strings.Join(slices.DeleteFunc(strings.Split(refs, "\n"), func(line string) bool {
		return strings.HasPrefix(line, "refs/heads/backup/")
	}), "\n")
}

func TestRenameTheCurrentBranchInTheMiddleOfAStack(t *testing.T) {
	c, trunk := renameStack(t)
	before := c.state()

	out := c.st("rename", "bb")

	assertContains(t, out, "Renamed 'b' to 'bb'")
	assertContains(t, out, "Children now on 'bb': c, d")
	c.wantRenamed(before, "b", "bb")
	c.wantParents(map[string]string{"a": trunk, "bb": "a", "c": "bb", "d": "bb"})
	if got := c.git("symbolic-ref", "--short", "HEAD"); got != "bb" {
		t.Errorf("HEAD is on %s, want bb", got)
	}
	if strings.Contains(out, "origin") {
		t.Errorf("b was never pushed, but the output speaks of origin:\n%s", out)
	}

	// Nothing is left to restack.
	renamed := c.state()
	c.git("checkout", "--quiet", "c")
	c.st("restack")
	if after := c.state(); withoutBackups(after.refs) != renamed.refs {
		t.Errorf("a restack after the rename moved branches:\n%s\nwant\n%s", after.refs, renamed.refs)
	}
}

func TestRenameANamedBranch(t *testing.T) {
	for name, checkout := range map[string][]string{
		"from another branch":  {"c"},
		"from the trunk":       {"-"}, // replaced below
		"from a detached HEAD": {"--detach", "c"},
	} {
		t.Run(name, func(t *testing.T) {
			c, trunk := renameStack(t)
			if checkout[0] == "-" {
				checkout = []string{trunk}
			}
			c.git(append([]string{"checkout", "--quiet"}, checkout...)...)
			head := c.git("rev-parse", "--abbrev-ref", "HEAD")
			before := c.state()

			c.st("rename", "b", "bb")

			c.wantRenamed(before, "b", "bb")
			if got := c.git("rev-parse", "--abbrev-ref", "HEAD"); got != head {
				t.Errorf("HEAD is on %s, want %s", got, head)
			}
		})
	}
}

func TestRenameTheTip(t *testing.T) {
	c, _ := renameStack(t)
	before := c.state()

	out := c.st("rename", "c", "feature/c")

	c.wantRenamed(before, "c", "feature/c")
	if strings.Contains(out, "Children") {
		t.Errorf("c has no children, but the output speaks of some:\n%s", out)
	}
}

func TestRenameToANameBelowTheOldOneAndBack(t *testing.T) {
	c, _ := renameStack(t)
	before := c.state()

	c.st("rename", "b", "b/x")
	c.wantRenamed(before, "b", "b/x")
	before = c.state()
	c.st("rename", "b/x", "b")
	c.wantRenamed(before, "b/x", "b")
}

func TestRenameABranchCheckedOutInAnotherWorktree(t *testing.T) {
	c, _ := renameStack(t)
	c.git("checkout", "--quiet", "a")
	worktree := &clone{t, filepath.Join(t.TempDir(), "worktree")}
	c.git("worktree", "add", "--quiet", worktree.dir, "b")
	before := c.state()

	c.st("rename", "b", "bb")

	c.wantRenamed(before, "b", "bb")
	if got := worktree.git("symbolic-ref", "--short", "HEAD"); got != "bb" {
		t.Errorf("the worktree's HEAD is on %s, want bb", got)
	}

	// And its own branch, from inside it.
	before = c.state()
	worktree.st("rename", "bbb")
	c.wantRenamed(before, "bb", "bbb")
}

func TestRenameInSharedMode(t *testing.T) {
	c, _ := renameStack(t)
	c.st("graph", "share")
	before := c.state()

	c.st("rename", "bb")

	c.wantRenamed(before, "b", "bb")
}

func TestRenameRefuses(t *testing.T) {
	c, trunk := renameStack(t)
	c.git("branch", "loose")
	c.git("tag", "v1")
	// x is someone else's branch, which this clone knows only from origin.
	c.git("push", "--quiet", "origin", "a:refs/heads/x")
	c.git("fetch", "--quiet")
	before := c.state()

	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"the trunk":               {[]string{trunk, "new"}, "cannot rename the root branch '" + trunk + "'"},
		"a branch not in a stack": {[]string{"loose", "new"}, "branch 'loose' is not in the stack"},
		"no branch at all":        {[]string{"nope", "new"}, "branch 'nope' is not in the stack"},
		"its own name":            {[]string{"b"}, "branch is already named 'b'"},
		"the trunk's name":        {[]string{trunk}, "'" + trunk + "' is the trunk"},
		"a stacked branch's name": {[]string{"c"}, "branch 'c' already exists"},
		"a loose branch's name":   {[]string{"loose"}, "branch 'loose' already exists"},
		"a tag's name":            {[]string{"v1"}, "branch 'v1' already exists"},
		"a name only origin has":  {[]string{"x"}, "branch 'x' already exists on origin"},
		"an invalid name":         {[]string{"b..c"}, "not a valid branch name"},
		"a name like an option":   {[]string{"--", "b", "-f"}, "not a valid branch name"},
		"a name under another":    {[]string{"b", "a/x"}, "a/x"},
	} {
		t.Run(name, func(t *testing.T) {
			c.t = t
			out, err := c.try(append([]string{"rename"}, tc.args...)...)
			if err == nil {
				t.Errorf("st rename %v succeeded:\n%s", tc.args, out)
			}
			assertContains(t, out, tc.want)
			c.wantUnchanged(before)
		})
	}
}

func TestRenameRefusesOnADetachedHeadWithoutABranch(t *testing.T) {
	c, _ := renameStack(t)
	c.git("checkout", "--quiet", "--detach")
	before := c.state()

	out, err := c.try("rename", "bb")

	if err == nil {
		t.Errorf("succeeded:\n%s", out)
	}
	assertContains(t, out, "HEAD is detached")
	c.wantUnchanged(before)
}

func TestRenameABranchThatGitRenamedAlready(t *testing.T) {
	c, _ := renameStack(t)
	c.git("branch", "-m", "b", "bb")
	before := c.state()

	out, err := c.try("rename", "b", "bb")

	if err == nil {
		t.Errorf("succeeded:\n%s", out)
	}
	assertContains(t, out, "branch 'b' is not in this clone")
	assertContains(t, out, "run 'git branch -m bb b', then 'st rename b bb'")
	c.wantUnchanged(before)

	// The advice works.
	c.git("branch", "-m", "bb", "b")
	c.st("rename", "b", "bb")
	c.git("rev-parse", "--verify", "refs/heads/bb")

	c.git("branch", "-m", "bb", "elsewhere")
	out, err = c.try("rename", "bb", "other")
	if err == nil {
		t.Errorf("succeeded:\n%s", out)
	}
	assertContains(t, out, "branch 'bb' is not in this clone")
}

// stopRestack makes a restack of the whole of c's stack stop on a conflict in a.
func (c *clone) stopRestack(trunk string) {
	c.t.Helper()
	c.git("checkout", "--quiet", trunk)
	c.commit("a.txt", "conflicting")
	c.git("checkout", "--quiet", "c")
	if out, err := c.try("restack"); err == nil {
		c.t.Fatalf("the restack did not stop:\n%s", out)
	}
}

func TestRenameIsRefusedWhileARestackOfTheBranchIsStopped(t *testing.T) {
	c, trunk := renameStack(t)
	worktree := &clone{t, filepath.Join(t.TempDir(), "worktree")}
	c.git("worktree", "add", "--quiet", "-b", "elsewhere", worktree.dir, trunk)
	c.stopRestack(trunk)
	before := c.state()

	for _, from := range []*clone{c, worktree} {
		out, err := from.try("rename", "b", "bb")
		if err == nil {
			t.Errorf("succeeded:\n%s", out)
		}
		assertContains(t, out, "a restack of 'b' is stopped on a conflict")
		assertContains(t, out, "st continue")
		c.wantUnchanged(before)
	}
	// d is not being restacked.
	c.st("rename", "d", "dd")

	c.st("abort")
	c.st("rename", "b", "bb")
	if got := c.parents()["c"]; got != "bb" {
		t.Errorf("c is on %s, want bb", got)
	}
}

func TestRenameIsNotStoppedByTheRecordOfAnAbandonedRestack(t *testing.T) {
	c, trunk := renameStack(t)
	c.stopRestack(trunk)
	c.git("rebase", "--abort") // which leaves st's record of the restack

	c.st("rename", "b", "bb")

	if got := c.parents()["c"]; got != "bb" {
		t.Errorf("c is on %s, want bb", got)
	}
}

func TestRenameAPushedBranchLeavesOriginAloneAndSaysSo(t *testing.T) {
	c, _ := renameStack(t)
	c.git("checkout", "--quiet", "c")
	c.st("sync")
	old := c.onRemote("b")
	c.git("checkout", "--quiet", "b")
	before := c.state()

	out := c.st("rename", "bb")

	c.wantRenamed(before, "b", "bb")
	assertContains(t, out, "'b' is still on origin")
	assertContains(t, out, "gh pr edit <number> --base bb")
	// 'git push' and 'git pull' would go to the old branch.
	c.gitFails("rev-parse", "--verify", "--quiet", "bb@{upstream}")
	if got := c.onRemote("bb"); got != "" {
		t.Errorf("rename pushed bb to the remote")
	}

	c.st("sync")
	if got := c.git("rev-parse", "--abbrev-ref", "bb@{upstream}"); got != "origin/bb" {
		t.Errorf("after a sync bb tracks %s, want origin/bb", got)
	}
	if got := c.onRemote("bb"); got != c.git("rev-parse", "bb") {
		t.Errorf("after a sync bb is at %q on the remote", got)
	}
	if got := c.onRemote("b"); got != old {
		t.Errorf("b on the remote went from %s to %q", old, got)
	}
}

func TestRenameKeepsAnUpstreamThatIsNotTheOldName(t *testing.T) {
	c, trunk := renameStack(t)
	c.git("branch", "--quiet", "--set-upstream-to=origin/"+trunk, "c")

	out := c.st("rename", "c", "cc")

	if got := c.git("rev-parse", "--abbrev-ref", "cc@{upstream}"); got != "origin/"+trunk {
		t.Errorf("cc tracks %s, want origin/%s", got, trunk)
	}
	if strings.Contains(out, "on origin") {
		t.Errorf("c was never pushed:\n%s", out)
	}
}

func TestRenameAPushedTipSpeaksOfNoChildren(t *testing.T) {
	c, _ := renameStack(t)
	c.git("checkout", "--quiet", "c")
	c.st("sync")

	out := c.st("rename", "cc")

	assertContains(t, out, "'c' is still on origin")
	if strings.Contains(out, "--base") || strings.Contains(out, "Children") {
		t.Errorf("c has no children:\n%s", out)
	}
}

func TestRenameTakesTheAutomaticBackupsAlong(t *testing.T) {
	c, _ := renameStack(t)
	tip := c.git("rev-parse", "b")
	c.git("branch", "backup/auto/b/1700000000000000001", "a")
	c.git("branch", "backup/b/1700000000000000000", "a") // as an earlier st named it
	c.git("branch", "backup/auto/b/under/1700000000000000000", "a")
	c.git("branch", "backup/manual/2026-01-02_03-04-05/b", "a")

	c.st("rename", "bb")

	for _, name := range []string{
		"backup/auto/bb/1700000000000000001", "backup/auto/bb/1700000000000000000",
		"backup/auto/b/under/1700000000000000000", // of b/under
		"backup/manual/2026-01-02_03-04-05/b",     // a dated record
	} {
		c.git("rev-parse", "--verify", "--quiet", "refs/heads/"+name)
	}
	c.git("branch", "-f", "backup/auto/bb/1700000000000000001", tip)
	c.git("reset", "--quiet", "--hard", "a")
	c.st("restore")
	if got := c.git("rev-parse", "bb"); got != tip {
		t.Errorf("st restore put bb at %s, want its backup, %s", got, tip)
	}
}

func TestRenameFiresItsHookAlone(t *testing.T) {
	c, _ := renameStack(t)
	log := filepath.Join(t.TempDir(), "hooks.log")
	for _, event := range []string{"post-branch-rename", "post-branch-create", "post-branch-delete", "post-attach"} {
		dir := filepath.Join(c.dir, ".staccato", "hooks", event)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\necho \"$ST_EVENT $ST_BRANCH $(cat)\" >> " + log + "\n"
		if err := os.WriteFile(filepath.Join(dir, "log.sh"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	c.st("rename", "bb")

	fired, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(fired), "\n"); n != 1 {
		t.Errorf("%d hooks fired, want 1:\n%s", n, fired)
	}
	assertContains(t, string(fired), "post-branch-rename bb {")
	assertContains(t, string(fired), `"old_name":"b"`)
	assertContains(t, string(fired), `"parent":"a"`)
}

func TestRenameThatCannotBeRecordedIsTakenBack(t *testing.T) {
	c, _ := renameStack(t)
	before := c.state()
	file := filepath.Join(c.dir, ".git", "stack", "graph.json")
	if err := os.Chmod(file, 0o444); err != nil {
		t.Fatal(err)
	}

	out, err := c.try("rename", "bb")

	if err == nil {
		t.Skip("the file could be written all the same, as root can")
	}
	assertContains(t, out, "failed to save graph")
	c.wantUnchanged(before)
}

func TestRenameWithoutPublishingLeavesNoMetadata(t *testing.T) {
	c, _ := renameStack(t)
	c.st("rename", "bb")
	if got := c.git("for-each-ref", "refs/staccato", "refs/staccato-remote"); got != "" {
		t.Errorf("rename made refs:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".git", "stack", "synced.json")); err == nil {
		t.Error("rename made synced.json")
	}
	data, err := os.ReadFile(filepath.Join(c.dir, ".git", "stack", "graph.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "renamed") {
		t.Errorf("the graph file records the rename, which no other clone needs:\n%s", data)
	}
}
