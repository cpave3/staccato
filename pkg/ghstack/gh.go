package ghstack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/cpave3/staccato/pkg/forge"
	"github.com/cpave3/staccato/pkg/version"
)

// Extension is the repository of the gh extension; others have its name too.
const Extension = "github/gh-stack"

// minVersion is the oldest gh-stack whose behavior is known.
const minVersion = "v0.3.0"

// openPRLimit is far above the open pull requests of any repository st is for.
const openPRLimit = 1000

// GH is GitHub as the GitHub CLI and its gh-stack extension show it.
type GH struct {
	Owner, Repo string
	// Dir is the repository, where gh stack keeps its lock.
	Dir string
	// Warnings is where gh stack's warnings go.
	Warnings io.Writer
}

// Check makes sure that gh and the gh-stack extension are installed. The exit
// status of 'gh stack' cannot tell: without the extension, gh offers to install
// it and exits 0.
func (gh *GH) Check() error {
	if err := forge.CheckGH(); err != nil {
		return err
	}
	out, err := gh.run("extension", "list")
	if err != nil {
		return fmt.Errorf("failed to list gh's extensions: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		// Name, repository and version; the last two can be empty.
		fields := append(strings.Split(line, "\t"), "", "")
		if fields[0] != "gh stack" {
			continue
		}
		repo, installed := strings.TrimSpace(fields[1]), strings.TrimSpace(fields[2])
		if repo == Extension && version.Newer(minVersion, installed) {
			return fmt.Errorf("gh stack %s is too old: run 'gh extension upgrade stack'", installed)
		}
		if repo == Extension || repo == "" && gh.isLocalBuild() {
			return nil
		}
	}
	return fmt.Errorf("gh stack is not installed: run 'gh extension install %s'", Extension)
}

// isLocalBuild reports whether the extension that was installed from a local
// directory is gh-stack.
func (gh *GH) isLocalBuild() bool {
	out, err := gh.run("stack", "--version")
	return err == nil && strings.HasPrefix(string(out), "gh stack version ")
}

func (gh *GH) OpenPRs() ([]PR, error) {
	out, err := gh.run("pr", "list", "--state", "open", "--limit", strconv.Itoa(openPRLimit),
		"--json", "number,url,headRefName,headRefOid,baseRefName,isCrossRepository,autoMergeRequest")
	if err != nil {
		return nil, fmt.Errorf("failed to list pull requests: %w", err)
	}
	var items []struct {
		Number            int
		URL               string
		HeadRefName       string
		HeadRefOid        string
		BaseRefName       string
		IsCrossRepository bool
		AutoMergeRequest  *struct{}
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, fmt.Errorf("failed to parse the pull request list: %w", err)
	}
	if len(items) == openPRLimit {
		// One that is missing would be taken out of its stack.
		return nil, fmt.Errorf("the repository has too many open pull requests (%d or more)", openPRLimit)
	}
	prs := make([]PR, len(items))
	for i, item := range items {
		prs[i] = PR{
			Number: item.Number, URL: item.URL, Head: item.HeadRefName, HeadSHA: item.HeadRefOid,
			Base: item.BaseRefName, Fork: item.IsCrossRepository, AutoMerge: item.AutoMergeRequest != nil,
		}
	}
	return prs, nil
}

func (gh *GH) Queued(numbers []int) (map[int]bool, error) {
	var query strings.Builder
	query.WriteString("query($owner:String!,$name:String!){repository(owner:$owner,name:$name){")
	for _, n := range numbers {
		fmt.Fprintf(&query, "p%d:pullRequest(number:%d){mergeQueueEntry{id}} ", n, n)
	}
	query.WriteString("}}")
	out, err := gh.run("api", "graphql", "-f", "query="+query.String(), "-f", "owner="+gh.Owner, "-f", "name="+gh.Repo)
	if err != nil {
		return nil, fmt.Errorf("failed to read the merge queue: %w", err)
	}
	var answer struct {
		Data struct {
			Repository map[string]struct{ MergeQueueEntry *struct{} }
		}
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		return nil, fmt.Errorf("failed to parse the merge queue: %w", err)
	}
	queued := map[int]bool{}
	for _, n := range numbers {
		queued[n] = answer.Data.Repository[fmt.Sprintf("p%d", n)].MergeQueueEntry != nil
	}
	return queued, nil
}

func (gh *GH) StackOf(number int) (*Stack, error) {
	out, err := gh.run("api", fmt.Sprintf("repos/%s/%s/stacks?pull_request=%d", gh.Owner, gh.Repo, number))
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return nil, fmt.Errorf("stacked pull requests are not enabled for %s/%s", gh.Owner, gh.Repo)
		}
		return nil, fmt.Errorf("failed to read the stack of #%d: %w", number, err)
	}
	var stacks []struct {
		Number       int
		PullRequests []struct {
			Number   int
			State    string
			MergedAt *string `json:"merged_at"`
			Head     struct{ Ref string }
		} `json:"pull_requests"`
	}
	if err := json.Unmarshal(out, &stacks); err != nil {
		return nil, fmt.Errorf("failed to parse the stack of #%d: %w", number, err)
	}
	if len(stacks) == 0 {
		return nil, nil
	}
	s := &Stack{Number: stacks[0].Number}
	for _, pr := range stacks[0].PullRequests {
		merged := pr.MergedAt != nil && *pr.MergedAt != ""
		s.PRs = append(s.PRs, StackPR{
			Number: pr.Number, Head: pr.Head.Ref, Merged: merged, Closed: !merged && pr.State == "closed",
		})
	}
	return s, nil
}

func (gh *GH) Unstack(stack int) error {
	return gh.stack("unstack", strconv.Itoa(stack))
}

// Link passes addresses: gh stack link pushes what names a branch, and opens
// pull requests for it.
func (gh *GH) Link(base string, urls []string) error {
	return gh.stack(append([]string{"link", "--base", base}, urls...)...)
}

func (gh *GH) Append(stack int, urls []string) error {
	return gh.stack(append([]string{"link", strconv.Itoa(stack)}, urls...)...)
}

func (gh *GH) SetBase(number int, base string) error {
	_, err := gh.run("api", "--method", "PATCH", fmt.Sprintf("repos/%s/%s/pulls/%d", gh.Owner, gh.Repo, number), "-f", "base="+base)
	if err != nil {
		return fmt.Errorf("failed to change the base of #%d to %s: %w", number, base, err)
	}
	return nil
}

// stack runs a gh stack command. It prints everything on standard error, for
// people; only its warnings are passed on.
func (gh *GH) stack(args ...string) error {
	cmd := gh.command(append([]string{"stack"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("gh stack %s failed: %w", args[0], explain(err, string(out)))
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "⚠") && gh.Warnings != nil {
			fmt.Fprintln(gh.Warnings, line)
		}
	}
	return nil
}

func (gh *GH) run(args ...string) ([]byte, error) {
	cmd := gh.command(args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, explain(err, stderr.String())
	}
	return out, nil
}

// command is a gh that works on origin's repository, never prompts, and prints
// plain output whatever the user's environment says.
func (gh *GH) command(args ...string) *exec.Cmd {
	cmd := exec.Command("gh", args...)
	cmd.Dir = gh.Dir
	cmd.Env = append(os.Environ(),
		"GH_HOST=github.com",
		"GH_REPO=github.com/"+gh.Owner+"/"+gh.Repo,
		"GH_PROMPT_DISABLED=1",
		"GH_FORCE_TTY=",
		"CLICOLOR_FORCE=0",
	)
	return cmd
}

// explain is what gh printed about its failure, or else the failure.
func explain(err error, output string) error {
	if msg := strings.TrimSpace(output); msg != "" {
		return errors.New(msg)
	}
	return err
}
