// Package stackmeta keeps each stacked branch's place in its stack in a git
// ref of its own, so that a stack can be pushed and fetched with its branches.
//
// A branch has up to three records in a clone:
//
//   - the local one, refs/staccato/meta/<branch>: what this clone says;
//   - the fetched one, refs/staccato-remote/origin/<branch>: what origin said
//     when last fetched. It is kept apart from the local one, because a fetch
//     may overwrite or prune it at any time;
//   - the agreed one, in .git/stack/synced.json: what both said when they last
//     said the same.
//
// Comparing the three tells an edit made here from an edit made elsewhere.
package stackmeta

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/cpave3/staccato/pkg/graph"
)

const (
	// Format is the version of the document in a metadata ref. Raise it only
	// for a change an older st cannot read.
	Format = 1
	// RefPrefix holds one ref per stacked branch, here and on the remote.
	RefPrefix = "refs/staccato/meta/"
	// TrackingPrefix holds origin's metadata refs as last fetched.
	TrackingPrefix = "refs/staccato-remote/origin/"
	// Refspec makes 'git fetch' bring origin's metadata into TrackingPrefix.
	Refspec = "+" + RefPrefix + "*:" + TrackingPrefix + "*"
	// GraphsRefspec fetches the per-user graphs of 'st graph share'.
	GraphsRefspec = "+" + graph.SharedGraphRefPrefix + "*:" + graph.SharedGraphRefPrefix + "*"
	// LegacyRefspec is what 'st graph share' used to configure. It would fetch
	// origin's metadata over this clone's own, and prune what is not pushed.
	LegacyRefspec = "+refs/staccato/*:refs/staccato/*"

	remote = "origin"
	// maxBlob is far above any metadata document; a larger blob is not one.
	maxBlob = 64 * 1024
	// maxRenames is far above how often a branch is renamed.
	maxRenames = 100
)

// Entry is the document in a metadata ref.
type Entry struct {
	Format int    `json:"format"`
	Parent string `json:"parent"`
	// Base is the commit of Parent the branch was last stacked on.
	Base string `json:"base"`
	// Trunk is the branch the whole stack stands on.
	Trunk string `json:"trunk"`
	// RenamedFrom are the names other clones may know the branch by.
	RenamedFrom []string `json:"renamed_from,omitempty"`
}

// newEntry is the document for b, a branch of g.
func newEntry(b *graph.Branch, g *graph.Graph) Entry {
	earlier := g.RenamedFrom(b.Name)
	return Entry{Format: Format, Parent: b.Parent, Base: b.BaseSHA, Trunk: g.Root, RenamedFrom: earlier[:min(len(earlier), maxRenames)]}
}

func encode(e Entry) []byte {
	// A struct of strings and an int always marshals.
	data, _ := json.Marshal(e)
	return append(data, '\n')
}

var shaPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// decode reads a metadata document. It comes from another machine, so nothing
// in it reaches git before it is checked.
func decode(data []byte) (Entry, error) {
	var e Entry
	if err := json.Unmarshal(data, &e); err != nil {
		return Entry{}, fmt.Errorf("is not a metadata document: %w", err)
	}
	if e.Format > Format {
		return Entry{}, fmt.Errorf("has format %d, which needs a newer st", e.Format)
	}
	if e.Format < 1 {
		return Entry{}, fmt.Errorf("has no format")
	}
	if !shaPattern.MatchString(e.Base) {
		return Entry{}, fmt.Errorf("names the base %q, which is not a commit id", e.Base)
	}
	if len(e.RenamedFrom) > maxRenames {
		return Entry{}, fmt.Errorf("has %d earlier names, more than %d", len(e.RenamedFrom), maxRenames)
	}
	for _, name := range append([]string{e.Parent, e.Trunk}, e.RenamedFrom...) {
		if err := CheckBranchName(name); err != nil {
			return Entry{}, err
		}
	}
	return e, nil
}

// CheckBranchName refuses a name that is not a branch name by git's rules (see
// git check-ref-format), or that git would read as something else. It checks
// without running git, because every st command checks every stacked branch.
func CheckBranchName(name string) error {
	bad := name == "" || name == "HEAD" || name == "@" ||
		strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") ||
		strings.ContainsAny(name, " ~^:?*[\\\x7f") ||
		strings.ContainsFunc(name, func(c rune) bool { return c < 0x20 })
	for _, part := range strings.Split(name, "/") {
		bad = bad || part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock")
	}
	if bad {
		return fmt.Errorf("names %q, which is not a valid branch name", name)
	}
	return nil
}
