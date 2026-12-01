package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ghState is what the fake gh answers: the pull requests, and the stack of each
// pull request that is in one.
type ghState struct {
	prs    string
	stacks map[int]string
}

// stackGH is a fake gh that logs how it is called.
type stackGH struct {
	t   *testing.T
	dir string
}

const officialGHStack = "gh stack\tgithub/gh-stack\tv0.3.0"

// fakeStackGH puts a gh on the PATH that lists extensions and answers with
// before, then, once it has been told to link, unstack or change a base, with
// after. Like the real one, 'gh stack' exits 0 when it is not installed.
func fakeStackGH(t *testing.T, extensions string, before, after ghState) *stackGH {
	t.Helper()
	dir := t.TempDir()
	write := func(sub string, st ghState) {
		os.MkdirAll(filepath.Join(dir, sub), 0o755)
		os.WriteFile(filepath.Join(dir, sub, "prs.json"), []byte(st.prs), 0o644)
		for pr, js := range st.stacks {
			os.WriteFile(filepath.Join(dir, sub, fmt.Sprintf("stack-%d.json", pr)), []byte(js), 0o644)
		}
	}
	write("now", before)
	write("after", after)
	os.WriteFile(filepath.Join(dir, "extensions"), []byte(extensions+"\n"), 0o644)
	script := `#!/bin/sh
cd '` + dir + `'
echo "$*" >> log
changed() { rm -rf now; cp -r after now; }
case "$1 $2" in
"extension list") cat extensions ;;
"pr list")
  # As gh does, also with NO_COLOR.
  case "$CLICOLOR_FORCE" in "" | 0) ;; *) printf '\033[1m' ;; esac
  if [ -n "$GH_FORCE_TTY" ]; then printf '\033[1m'; fi
  cat now/prs.json ;;
"api graphql") if [ -f queue ]; then cat queue; else echo '{"data":{"repository":{}}}'; fi ;;
"api --method") changed; echo '{}' ;;
"api repos/acme/repo/stacks?pull_request="*)
  n="${2##*=}"
  if [ -f notfound ]; then echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi
  if [ -f "now/stack-$n.json" ]; then cat "now/stack-$n.json"; else echo '[]'; fi ;;
"stack --version") cat version ;;
"stack link" | "stack unstack") changed ;;
*) echo "unexpected: $*" >&2; exit 1 ;;
esac
`
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &stackGH{t, dir}
}

// calls are the logged calls that begin with one of the prefixes.
func (f *stackGH) calls(prefixes ...string) []string {
	f.t.Helper()
	log, _ := os.ReadFile(filepath.Join(f.dir, "log"))
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		for _, prefix := range prefixes {
			if strings.HasPrefix(line, prefix) {
				calls = append(calls, line)
				break
			}
		}
	}
	return calls
}

// writes are the calls that change something on GitHub.
func (f *stackGH) writes() []string {
	return f.calls("stack", "pr edit", "pr create", "api --method")
}

func stackPRJSON(number int, head, base, sha string) string {
	return fmt.Sprintf(`{"number":%d,"headRefName":%q,"baseRefName":%q,"headRefOid":%q,"isCrossRepository":false,"autoMergeRequest":null,"url":"https://github.com/acme/repo/pull/%d"}`,
		number, head, base, sha, number)
}

func stackJSON(number int, prs ...int) string {
	members := make([]string, len(prs))
	for i, n := range prs {
		members[i] = fmt.Sprintf(`{"number":%d,"state":"open","merged_at":null,"head":{"ref":"b%d"}}`, n, n)
	}
	return fmt.Sprintf(`[{"number":%d,"base":{"ref":"main"},"open":true,"pull_requests":[%s]}]`, number, strings.Join(members, ","))
}

// pushedStack is a clone with the stack f1, f2 pushed to a remote that looks
// like acme/repo on GitHub, and what gh reports before and after linking them.
func pushedStack(t *testing.T) (c *clone, bare string, before, after ghState) {
	t.Helper()
	plain, trunk := newRemote(t)
	bare = filepath.Join(t.TempDir(), "github.com", "acme", "repo.git")
	os.MkdirAll(filepath.Dir(bare), 0o755)
	if err := os.Rename(plain, bare); err != nil {
		t.Fatal(err)
	}
	c = localCloneOf(t, bare)
	c.st("new", "f1")
	c.commit("f1.txt", "1")
	c.st("append", "f2")
	c.commit("f2.txt", "2")
	c.git("push", "--quiet", "origin", "f1", "f2")
	f1, f2 := c.git("rev-parse", "f1"), c.git("rev-parse", "f2")
	before = ghState{prs: "[" + stackPRJSON(11, "f1", trunk, f1) + "," + stackPRJSON(12, "f2", trunk, f2) + "]"}
	after = ghState{
		prs:    "[" + stackPRJSON(11, "f1", trunk, f1) + "," + stackPRJSON(12, "f2", "f1", f2) + "]",
		stacks: map[int]string{11: stackJSON(7, 11, 12), 12: stackJSON(7, 11, 12)},
	}
	return c, bare, before, after
}

func TestGHSyncLinksByURLWithoutPushing(t *testing.T) {
	c, bare, before, after := pushedStack(t)
	trunk := loadGraphInDir(t, c.dir).Root
	gh := fakeStackGH(t, officialGHStack, before, after)
	refs := func() string { return c.git("for-each-ref") + c.git("ls-remote", bare) }
	had := refs()

	out := c.st("gh-sync")

	assertContains(t, out, "Linked #11 (f1), #12 (f2) into a stack on "+trunk)
	assertContains(t, out, "GitHub's stack now matches.")
	want := "stack link --base " + trunk + " https://github.com/acme/repo/pull/11 https://github.com/acme/repo/pull/12"
	if got := gh.writes(); len(got) != 1 || got[0] != want {
		t.Errorf("gh was told %q, want %q", got, want)
	}
	if refs() != had {
		t.Error("gh-sync changed refs here or on origin")
	}

	out = c.st("gh-sync", "f1")
	assertContains(t, out, "GitHub's stack already matches.")
	if got := gh.writes(); len(got) != 1 {
		t.Errorf("a second run wrote %q", got[1:])
	}
}

func TestGHSyncAppendsToAStack(t *testing.T) {
	c, _, _, before := pushedStack(t)
	c.st("append", "f3")
	c.commit("f3.txt", "3")
	c.git("push", "--quiet", "origin", "f3")
	after := ghState{stacks: map[int]string{11: stackJSON(7, 11, 12, 13)}}
	pr := stackPRJSON(13, "f3", "f2", c.git("rev-parse", "f3"))
	before.prs = strings.TrimSuffix(before.prs, "]") + "," + pr + "]"
	after.prs = before.prs
	gh := fakeStackGH(t, officialGHStack, before, after)

	assertContains(t, c.st("gh-sync"), "Added #13 (f3) to the top of stack 7")

	want := "stack link 7 https://github.com/acme/repo/pull/13"
	if got := gh.writes(); len(got) != 1 || got[0] != want {
		t.Errorf("gh was told %q, want %q", got, want)
	}
}

func TestGHSyncReadsTheStateOfPullRequests(t *testing.T) {
	t.Run("merged", func(t *testing.T) {
		c, _, _, after := pushedStack(t)
		after.stacks = map[int]string{11: strings.Replace(stackJSON(7, 10, 11, 12),
			`"state":"open","merged_at":null`, `"state":"closed","merged_at":"2026-11-30T00:00:00Z"`, 1)}
		fakeStackGH(t, officialGHStack, after, after)
		assertContains(t, c.st("gh-sync"), "GitHub's stack already matches.")
	})

	t.Run("closed", func(t *testing.T) {
		c, _, _, after := pushedStack(t)
		after.stacks = map[int]string{11: strings.Replace(stackJSON(7, 11, 12, 13),
			`"number":13,"state":"open"`, `"number":13,"state":"closed"`, 1)}
		fakeStackGH(t, officialGHStack, after, after)
		assertContains(t, c.st("gh-sync", "--dry-run"), "Would unstack stack 7")
	})

	t.Run("auto_merge", func(t *testing.T) {
		c, _, before, after := pushedStack(t)
		before.prs = strings.Replace(before.prs, `"autoMergeRequest":null`, `"autoMergeRequest":{"mergeMethod":"SQUASH"}`, 1)
		gh := fakeStackGH(t, officialGHStack, before, after)
		assertContains(t, c.stFails("gh-sync"), "#11 (f1) has auto-merge enabled")
		if got := gh.writes(); len(got) != 0 {
			t.Errorf("gh was told %q", got)
		}
	})

	t.Run("queued", func(t *testing.T) {
		c, _, before, after := pushedStack(t)
		gh := fakeStackGH(t, officialGHStack, before, after)
		os.WriteFile(filepath.Join(gh.dir, "queue"),
			[]byte(`{"data":{"repository":{"p11":{"mergeQueueEntry":null},"p12":{"mergeQueueEntry":{"id":"MQE_1"}}}}}`), 0o644)
		assertContains(t, c.stFails("gh-sync"), "#12 (f2) is in the merge queue")
		if got := gh.writes(); len(got) != 0 {
			t.Errorf("gh was told %q", got)
		}
	})
}

func TestGHSyncUnstacksFirst(t *testing.T) {
	c, _, before, after := pushedStack(t)
	trunk := loadGraphInDir(t, c.dir).Root
	// GitHub has f2 below f1 and, on top, a branch that st does not track.
	other := stackPRJSON(13, "other", "f1", "0")
	before.prs = strings.TrimSuffix(before.prs, "]") + "," + other + "]"
	before.stacks = map[int]string{11: stackJSON(5, 12, 11, 13), 12: stackJSON(5, 12, 11, 13)}
	// The fake cannot be told to unstack only, so it is not asked for more.
	gh := fakeStackGH(t, officialGHStack, before, after)

	out := c.st("gh-sync", "--dry-run")
	for _, want := range []string{
		"Would unstack stack 5 (#12 (f2), #11 (f1), #13 (other))",
		"Would link #11 (f1), #12 (f2) into a stack on " + trunk,
		"#13 (other) leaves stack 5 and keeps its base f1",
	} {
		assertContains(t, out, want)
	}
	if got := gh.writes(); len(got) != 0 {
		t.Errorf("the dry run wrote %q", got)
	}

	out = c.stFails("gh-sync")
	assertContains(t, out, "still in stack 7")
	if got := gh.writes(); len(got) != 1 || got[0] != "stack unstack 5" {
		t.Errorf("gh was told %q, want to unstack stack 5 only", got)
	}
}

func TestGHSyncParksAReversedPullRequest(t *testing.T) {
	c, _, before, _ := pushedStack(t)
	trunk := loadGraphInDir(t, c.dir).Root
	f1, f2 := c.git("rev-parse", "f1"), c.git("rev-parse", "f2")
	// The pull requests are f2 below f1, as in GitHub before a st move.
	before.prs = "[" + stackPRJSON(11, "f1", "f2", f1) + "," + stackPRJSON(12, "f2", trunk, f2) + "]"
	parked := ghState{prs: before.prs}
	gh := fakeStackGH(t, officialGHStack, before, parked)
	c.commit("more.txt", "unpushed")

	out := c.stFails("gh-sync")

	assertContains(t, out, "Changed the base of #11 (f1) to "+trunk)
	assertContains(t, out, "run 'st sync', then 'st gh-sync' again")
	want := "api --method PATCH repos/acme/repo/pulls/11 -f base=" + trunk
	if got := gh.writes(); len(got) != 1 || got[0] != want {
		t.Errorf("gh was told %q, want %q", got, want)
	}
}

func TestGHSyncReadsGHWhenTheUserForcesColor(t *testing.T) {
	c, _, _, after := pushedStack(t)
	fakeStackGH(t, officialGHStack, after, after)
	t.Setenv("CLICOLOR_FORCE", "1")
	t.Setenv("GH_FORCE_TTY", "80")
	assertContains(t, c.st("gh-sync"), "GitHub's stack already matches.")
}

func TestGHSyncNamesSkippedBranches(t *testing.T) {
	c, _, before, after := pushedStack(t)
	fakeStackGH(t, officialGHStack, before, after)
	c.st("append", "f3")
	assertContains(t, c.st("gh-sync"), "f3: no open pull request, skipped")

	fakeStackGH(t, officialGHStack, ghState{prs: "[]"}, ghState{})
	assertContains(t, c.st("gh-sync"), "No branch of this stack has an open pull request")
}

func TestGHSyncNeedsGHStack(t *testing.T) {
	const hint = "gh stack is not installed: run 'gh extension install github/gh-stack'"

	for name, extensions := range map[string]string{
		"no_extension":                       "",
		"another_extension_of_the_same_name": "gh stack\tboneskull/gh-stack\tv1.0.0",
	} {
		t.Run(name, func(t *testing.T) {
			c, _, before, after := pushedStack(t)
			gh := fakeStackGH(t, extensions, before, after)
			assertContains(t, c.stFails("gh-sync"), hint)
			if got := gh.calls("stack"); len(got) != 0 {
				t.Errorf("gh stack was called: %q", got)
			}
		})
	}

	t.Run("too_old", func(t *testing.T) {
		c, _, before, after := pushedStack(t)
		gh := fakeStackGH(t, "gh stack\tgithub/gh-stack\tv0.2.9", before, after)
		assertContains(t, c.stFails("gh-sync"), "gh stack v0.2.9 is too old: run 'gh extension upgrade stack'")
		if got := gh.writes(); len(got) != 0 {
			t.Errorf("gh was told %q", got)
		}
	})

	t.Run("a_development_build_counts", func(t *testing.T) {
		c, _, before, after := pushedStack(t)
		gh := fakeStackGH(t, "gh stack\t\t", before, after)
		os.WriteFile(filepath.Join(gh.dir, "version"), []byte("gh stack version dev\n"), 0o644)
		c.st("gh-sync")
		if got := gh.calls("stack link"); len(got) != 1 {
			t.Errorf("link calls = %q, want one", got)
		}
	})

	t.Run("a_local_extension_that_is_something_else_does_not", func(t *testing.T) {
		c, _, before, after := pushedStack(t)
		gh := fakeStackGH(t, "gh stack\t\t", before, after)
		os.WriteFile(filepath.Join(gh.dir, "version"), []byte("stacker 1.0\n"), 0o644)
		assertContains(t, c.stFails("gh-sync"), hint)
	})

	t.Run("stacks_not_enabled", func(t *testing.T) {
		c, _, before, after := pushedStack(t)
		gh := fakeStackGH(t, officialGHStack, before, after)
		os.WriteFile(filepath.Join(gh.dir, "notfound"), nil, 0o644)
		assertContains(t, c.stFails("gh-sync"), "stacked pull requests are not enabled for acme/repo")
	})

	t.Run("no_gh_and_other_commands_do_not_need_it", func(t *testing.T) {
		c, _, _, _ := pushedStack(t)
		bin := t.TempDir()
		git, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		os.Symlink(git, filepath.Join(bin, "git"))
		t.Setenv("PATH", bin)
		assertContains(t, c.stFails("gh-sync"), "gh CLI not found")
		assertContains(t, c.st("log"), "f2")
	})
}

// stFails runs an st command that has to fail, and returns what it printed.
func (c *clone) stFails(args ...string) string {
	c.t.Helper()
	out, err := c.try(args...)
	if err == nil {
		c.t.Fatalf("st %v in %s succeeded:\n%s", args, c.dir, out)
	}
	return out
}
