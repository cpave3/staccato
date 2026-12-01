// Package ghstack makes GitHub's stacks of pull requests, which the gh-stack
// extension of the GitHub CLI manages, match a stack of st's graph. It changes
// stacks and the bases of pull requests; it never pushes, and never creates or
// closes a pull request.
package ghstack

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cpave3/staccato/pkg/graph"
	"github.com/cpave3/staccato/pkg/restack"
)

// PR is an open pull request.
type PR struct {
	Number  int
	URL     string
	Head    string
	HeadSHA string
	Base    string
	// Fork: the head branch is in another repository.
	Fork      bool
	AutoMerge bool
}

// StackPR is a pull request as a member of a stack.
type StackPR struct {
	Number int
	Head   string
	Merged bool
	// Closed: closed without being merged.
	Closed bool
}

// Stack is a stack of pull requests on GitHub, bottom up.
type Stack struct {
	Number int
	PRs    []StackPR
}

// openPRs are the numbers of the stack's open pull requests, bottom up.
func (s *Stack) openPRs() []int {
	var open []int
	for _, pr := range s.PRs {
		if !pr.Merged && !pr.Closed {
			open = append(open, pr.Number)
		}
	}
	return open
}

func (s *Stack) hasClosed() bool {
	return slices.ContainsFunc(s.PRs, func(pr StackPR) bool { return pr.Closed })
}

// Client reads and changes pull requests and stacks on GitHub.
type Client interface {
	OpenPRs() ([]PR, error)
	// Queued says which of the pull requests are in a merge queue.
	Queued(numbers []int) (map[int]bool, error)
	// StackOf returns the stack that a pull request is in, or nil.
	StackOf(number int) (*Stack, error)
	// Unstack takes the pull requests out of a stack. Those that are merged or
	// queued stay.
	Unstack(stack int) error
	// Link makes a stack of pull requests that are in none, given bottom up,
	// and sets their bases.
	Link(base string, urls []string) error
	// Append adds pull requests that are in no stack to the top of one, and
	// sets their bases.
	Append(stack int, urls []string) error
	// SetBase changes the base of a pull request that is in no stack.
	SetBase(number int, base string) error
}

// Branch is a branch of the stack st has.
type Branch struct {
	Name   string
	Parent string
	// SHA is the local branch's tip, or "" when there is no local branch.
	SHA string
	// Above are all the branches stacked on this one, directly or not.
	Above []string
}

// Target is the stack GitHub is to have.
type Target struct {
	Root string
	// Branches of the stack, bottom up.
	Branches []Branch
	// IsLocalBranch reports whether there is a local branch of that name.
	IsLocalBranch func(string) bool
}

// TargetOf is the stack through branch in g: the branches below it, itself, and
// those above it as long as there is one.
func TargetOf(g *graph.Graph, branch string) (Target, error) {
	if branch == g.Root {
		return Target{}, fmt.Errorf("%s is the trunk: name a branch of the stack", branch)
	}
	if _, tracked := g.GetBranch(branch); !tracked {
		return Target{}, fmt.Errorf("branch '%s' is not in the stack — run 'st attach' first", branch)
	}
	names := restack.GetAncestors(g, branch)[1:]
	for top := branch; ; {
		children := g.GetChildren(top)
		if len(children) == 0 {
			break
		}
		if len(children) > 1 {
			return Target{}, fmt.Errorf("the stack of %s forks above it: name one of its tips, %s", branch, strings.Join(tips(g, branch), ", "))
		}
		top = children[0].Name
		names = append(names, top)
	}
	t := Target{Root: g.Root}
	for _, name := range names {
		b, tracked := g.GetBranch(name)
		if !tracked {
			return Target{}, fmt.Errorf("%s is stacked on %s, which is not in the stack — run 'st attach %s' first", names[1], name, name)
		}
		t.Branches = append(t.Branches, Branch{Name: name, Parent: b.Parent, Above: restack.GetDownstreamBranches(g, name)})
	}
	return t, nil
}

// tips are the branches above branch that have none above them.
func tips(g *graph.Graph, branch string) []string {
	var names []string
	for _, name := range restack.GetDownstreamBranches(g, branch) {
		if restack.IsBranchAtTip(g, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// State is what GitHub has of a target.
type State struct {
	// prs are the open pull requests of the repository by head branch.
	prs map[string][]PR
	// open are the same pull requests by number.
	open map[int]PR
	// stacks are the stacks that the target's pull requests are in, by number
	// of the pull request.
	stacks map[int]*Stack
	queued map[int]bool
}

// Read reads what GitHub has of t.
func Read(c Client, t Target) (State, error) {
	st, err := readPRs(c)
	if err != nil {
		return State{}, err
	}
	var numbers []int
	for _, b := range t.Branches {
		numbers = append(numbers, numbersOf(st.prs[b.Name])...)
	}
	if len(numbers) == 0 {
		return st, nil
	}
	if err := st.readStacks(c, numbers); err != nil {
		return State{}, err
	}
	st.queued, err = c.Queued(st.withStacked(numbers))
	return st, err
}

// readPRs reads the open pull requests, without those from forks.
func readPRs(c Client) (State, error) {
	open, err := c.OpenPRs()
	if err != nil {
		return State{}, err
	}
	st := State{prs: map[string][]PR{}, open: map[int]PR{}, stacks: map[int]*Stack{}}
	for _, pr := range open {
		if !pr.Fork {
			st.open[pr.Number] = pr
			st.prs[pr.Head] = append(st.prs[pr.Head], pr)
		}
	}
	return st, nil
}

// readStacks reads the stacks that the pull requests are in.
func (st State) readStacks(c Client, numbers []int) error {
	for _, n := range numbers {
		if _, known := st.stacks[n]; known {
			continue // a pull request is in one stack at most
		}
		s, err := c.StackOf(n)
		if err != nil {
			return err
		}
		if s == nil {
			continue
		}
		for _, pr := range s.PRs {
			st.stacks[pr.Number] = s
		}
	}
	return nil
}

// withStacked are the pull requests and the open ones stacked with them.
func (st State) withStacked(numbers []int) []int {
	all := slices.Clone(numbers)
	for n := range st.stacks {
		if _, open := st.open[n]; open && !slices.Contains(numbers, n) {
			all = append(all, n)
		}
	}
	slices.Sort(all)
	return all
}

// StepKind is what a step does.
type StepKind int

const (
	StepUnstack StepKind = iota
	StepLink
	StepAppend
	StepSetBase
)

// Step is one change on GitHub.
type Step struct {
	Kind StepKind
	// Stack is the stack that is unstacked or appended to.
	Stack int
	PRs   []PR
	// Base is the base of the bottom pull request.
	Base string
}

// Plan is what makes GitHub match.
type Plan struct {
	// PRs are the pull requests of the stack, bottom up.
	PRs   []PR
	Steps []Step
	// Skipped are the branches above the topmost pull request.
	Skipped []string
	// Unpushed are the branches that differ from their pull request. The stack
	// cannot be linked before they are pushed; the steps make pushing safe.
	Unpushed []string
	// Leaving are the pull requests that are not the target's and are taken
	// out of their stack.
	Leaving []Leaving
}

// Leaving is a pull request that leaves its stack and keeps its base.
type Leaving struct {
	Number int
	Head   string
	Base   string
	Stack  int
}

// Matches reports whether GitHub has the stack already.
func (p Plan) Matches() bool {
	return len(p.Steps) == 0 && len(p.Unpushed) == 0
}

// Err says why the stack does not match even after the plan's steps, or nil.
func (p Plan) Err() error {
	switch len(p.Unpushed) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("%s differs from its pull request: run 'st sync', then 'st gh-sync' again", p.Unpushed[0])
	default:
		return fmt.Errorf("%s differ from their pull requests: run 'st sync', then 'st gh-sync' again", strings.Join(p.Unpushed, ", "))
	}
}

// maxPRs is how many pull requests a stack on GitHub holds.
const maxPRs = 100

// MakePlan works out the changes that make GitHub match t. It fails when they
// could not be completed.
func MakePlan(t Target, st State) (Plan, error) {
	if err := checkBranches(t, st); err != nil {
		return Plan{}, err
	}
	prs := wanted(t, st)
	plan := Plan{PRs: prs}
	for i, b := range t.Branches {
		if i >= len(prs) {
			plan.Skipped = append(plan.Skipped, b.Name)
		}
	}
	if len(mismatches(t, st, prs)) == 0 {
		return plan, nil
	}
	if err := checkPRs(st, prs); err != nil {
		return Plan{}, err
	}
	if plan.Unpushed = unpushed(t, st); len(plan.Unpushed) > 0 {
		plan.park(t, st)
		return plan, nil
	}
	if step, ok := appendStep(t, st, prs); ok {
		plan.Steps = []Step{step}
		return plan, nil
	}
	plan.rebuild(t, st)
	return plan, nil
}

// rebuild adds the steps that take apart the stacks of the plan's pull requests
// and link them again.
func (p *Plan) rebuild(t Target, st State) {
	for _, s := range stacksOf(st, p.PRs) {
		p.unstack(st, s, p.PRs)
	}
	switch {
	case len(p.PRs) > 1:
		p.Steps = append(p.Steps, Step{Kind: StepLink, PRs: p.PRs, Base: t.Root})
	case p.PRs[0].Base != t.Root:
		p.Steps = append(p.Steps, Step{Kind: StepSetBase, PRs: p.PRs, Base: t.Root})
	}
}

// checkBranches makes sure that the target's pull requests are certain and
// without a gap. Afterwards they belong to its lowest branches.
func checkBranches(t Target, st State) error {
	var without []string // branches since the last one with a pull request
	var gap []string
	for _, b := range t.Branches {
		switch found := st.prs[b.Name]; len(found) {
		case 0:
			without = append(without, b.Name)
		case 1:
			gap = append(gap, without...)
			without = nil
		default:
			slices.SortFunc(found, func(a, b PR) int { return a.Number - b.Number })
			return fmt.Errorf("%s has more than one open pull request: %s", b.Name, list(found))
		}
	}
	if len(gap) > 0 {
		verb := "has"
		if len(gap) > 1 {
			verb = "have"
		}
		return fmt.Errorf("%s %s no open pull request, but a branch above it has one: run 'st pr make' on it, or 'st sync' if its pull request was merged", strings.Join(gap, ", "), verb)
	}
	return nil
}

// checkPRs makes sure that GitHub lets the pull requests be stacked.
func checkPRs(st State, prs []PR) error {
	if len(prs) > maxPRs {
		return fmt.Errorf("the stack has %d pull requests, but a stack on GitHub holds at most %d", len(prs), maxPRs)
	}
	for _, pr := range prs {
		if pr.AutoMerge {
			return fmt.Errorf("#%d (%s) has auto-merge enabled: turn it off first", pr.Number, pr.Head)
		}
		if st.queued[pr.Number] {
			return fmt.Errorf("#%d (%s) is in the merge queue: take it out first, or wait until it is merged", pr.Number, pr.Head)
		}
	}
	return nil
}

// unpushed are the branches whose pull request has other commits.
func unpushed(t Target, st State) []string {
	var names []string
	for _, b := range t.Branches {
		if found := st.prs[b.Name]; len(found) > 0 && b.SHA != "" && b.SHA != found[0].HeadSHA {
			names = append(names, b.Name)
		}
	}
	return names
}

// park adds the steps that put on the root every pull request whose base is
// above its branch in the target. Pushing such a base puts the pull request's
// commits into it, and GitHub then marks the pull request as merged.
func (p *Plan) park(t Target, st State) {
	var reversed []PR
	for _, b := range t.Branches {
		if found := st.prs[b.Name]; len(found) > 0 && slices.Contains(b.Above, found[0].Base) {
			reversed = append(reversed, found[0])
		}
	}
	for _, s := range stacksOf(st, reversed) {
		p.unstack(st, s, p.PRs)
	}
	for _, pr := range reversed {
		p.Steps = append(p.Steps, Step{Kind: StepSetBase, PRs: []PR{pr}, Base: t.Root})
	}
}

// unstack adds the step that takes s apart, and the pull requests that leave
// it for good because they are not in prs.
func (p *Plan) unstack(st State, s *Stack, prs []PR) {
	step := Step{Kind: StepUnstack, Stack: s.Number}
	for _, n := range s.openPRs() {
		pr, known := st.open[n]
		if !known || st.queued[n] {
			continue // a queued one stays in the stack
		}
		step.PRs = append(step.PRs, pr)
		if !slices.Contains(prs, pr) {
			p.Leaving = append(p.Leaving, Leaving{Number: n, Head: pr.Head, Base: pr.Base, Stack: s.Number})
		}
	}
	p.Steps = append(p.Steps, step)
}

// wanted are the pull requests of the target, bottom up.
func wanted(t Target, st State) []PR {
	var prs []PR
	for _, b := range t.Branches {
		if found := st.prs[b.Name]; len(found) > 0 {
			prs = append(prs, found[0])
		}
	}
	return prs
}

// stacksOf are the stacks that the pull requests are in.
func stacksOf(st State, prs []PR) []*Stack {
	var stacks []*Stack
	for _, pr := range prs {
		if s := st.stacks[pr.Number]; s != nil && !slices.Contains(stacks, s) {
			stacks = append(stacks, s)
		}
	}
	return stacks
}

// baseOf is the base that the i-th pull request is to have.
func baseOf(t Target, prs []PR, i int) string {
	if i == 0 {
		return t.Root
	}
	return prs[i-1].Head
}

func numbersOf(prs []PR) []int {
	numbers := make([]int, len(prs))
	for i, pr := range prs {
		numbers[i] = pr.Number
	}
	return numbers
}

// mismatches says in what GitHub differs from the target.
func mismatches(t Target, st State, prs []PR) []string {
	var wrong []string
	for i, pr := range prs {
		if base := baseOf(t, prs, i); pr.Base != base {
			wrong = append(wrong, fmt.Sprintf("#%d (%s) has the base %s instead of %s", pr.Number, pr.Head, pr.Base, base))
		}
	}
	stacks := stacksOf(st, prs)
	switch {
	case len(stacks) == 0 && len(prs) < 2:
	case len(stacks) == 1 && !stacks[0].hasClosed() && slices.Equal(stacks[0].openPRs(), numbersOf(prs)):
	default:
		wrong = append(wrong, fmt.Sprintf("%s are not one stack in this order", list(prs)))
	}
	return wrong
}

// appendStep adds the pull requests that are missing at the top of the one
// stack the others are in, when those are right as they are.
func appendStep(t Target, st State, prs []PR) (Step, bool) {
	stacks := stacksOf(st, prs)
	if len(stacks) != 1 || stacks[0].hasClosed() {
		return Step{}, false
	}
	s := stacks[0]
	have := s.openPRs()
	if len(have) >= len(prs) || !slices.Equal(have, numbersOf(prs[:len(have)])) {
		return Step{}, false
	}
	for i := range have {
		if prs[i].Base != baseOf(t, prs, i) {
			return Step{}, false
		}
	}
	// gh stack takes a number that is also a local branch for the branch, and
	// pushes it.
	if t.IsLocalBranch != nil && t.IsLocalBranch(strconv.Itoa(s.Number)) {
		return Step{}, false
	}
	return Step{Kind: StepAppend, Stack: s.Number, PRs: prs[len(have):], Base: prs[len(have)-1].Head}, true
}

// list names pull requests, such as "#1, #2".
func list(prs []PR) string {
	names := make([]string, len(prs))
	for i, pr := range prs {
		names[i] = fmt.Sprintf("#%d", pr.Number)
	}
	return strings.Join(names, ", ")
}

// Apply carries out the plan and checks the result. report is called after
// each step.
func Apply(c Client, t Target, plan Plan, report func(Step)) error {
	if plan.Matches() {
		return nil
	}
	if err := runSteps(c, plan.Steps, report); err != nil {
		return err
	}
	if err := plan.Err(); err != nil {
		return err
	}
	return verify(c, t)
}

func runSteps(c Client, steps []Step, report func(Step)) error {
	unstacked := false
	for _, step := range steps {
		if step.Kind == StepUnstack {
			unstacked = true
		} else if unstacked {
			if err := checkUnstacked(c, step.PRs); err != nil {
				return err
			}
		}
		if err := run(c, step); err != nil {
			if unstacked && step.Kind == StepLink {
				return fmt.Errorf("%w\n%s are not linked into a stack now: run 'st gh-sync' again", err, list(step.PRs))
			}
			return err
		}
		report(step)
	}
	return nil
}

// verify reads GitHub again: gh stack only warns about a base it could not
// change.
func verify(c Client, t Target) error {
	st, err := Read(c, t)
	if err != nil {
		return fmt.Errorf("failed to check the result: %w", err)
	}
	if wrong := mismatches(t, st, wanted(t, st)); len(wrong) > 0 {
		return fmt.Errorf("GitHub's stack still does not match: %s", strings.Join(wrong, "; "))
	}
	return nil
}

// checkUnstacked makes sure that the pull requests are in no stack, where gh
// stack would change their bases and then fail.
func checkUnstacked(c Client, prs []PR) error {
	for _, pr := range prs {
		s, err := c.StackOf(pr.Number)
		if err != nil {
			return err
		}
		if s != nil {
			return fmt.Errorf("#%d (%s) is still in stack %d after unstacking it: see why on GitHub, then run 'st gh-sync' again", pr.Number, pr.Head, s.Number)
		}
	}
	return nil
}

func run(c Client, step Step) error {
	urls := make([]string, len(step.PRs))
	for i, pr := range step.PRs {
		urls[i] = pr.URL
	}
	switch step.Kind {
	case StepUnstack:
		return c.Unstack(step.Stack)
	case StepLink:
		return c.Link(step.Base, urls)
	case StepAppend:
		return c.Append(step.Stack, urls)
	default:
		return c.SetBase(step.PRs[0].Number, step.Base)
	}
}
