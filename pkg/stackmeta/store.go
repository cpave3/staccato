package stackmeta

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/cpave3/staccato/pkg/git"
	"github.com/cpave3/staccato/pkg/graph"
)

// Store reads and writes a clone's metadata.
type Store struct {
	git    *git.Runner
	gitDir string
	// graphFile is the file the graph is kept in, or "" when that is a ref.
	graphFile string
	// enabled is whether it does anything.
	enabled bool
}

// NewStore returns the store of the clone whose common git directory is gitDir.
func NewStore(r *git.Runner, gitDir, graphFile string) *Store {
	return &Store{git: r, gitDir: gitDir, graphFile: graphFile, enabled: Enabled(r)}
}

// refs is every ref the metadata is compared with, by branch name.
type refs struct {
	local    map[string]string // the metadata this clone holds
	fetched  map[string]string // origin's metadata as last fetched
	heads    map[string]string // local branch tips
	tracking map[string]string // origin's branch tips as last fetched
}

// tip is the branch's commit: the local branch's, else origin's, else "".
func (r refs) tip(name string) string {
	if sha := r.heads[name]; sha != "" {
		return sha
	}
	return r.tracking[name]
}

// branchless reports that name is no branch, here or on origin: an entry that
// outlived its branch has nothing to tell other clones, and its metadata ref
// could be in the way of a branch whose name starts with it.
func (r refs) branchless(name string) bool {
	return r.tip(name) == "" && r.fetched[name] == ""
}

func (s *Store) readRefs() (refs, error) {
	out, err := s.git.Output(nil, "", "for-each-ref", "--format=%(objectname) %(refname)",
		RefPrefix, TrackingPrefix, "refs/heads/", "refs/remotes/"+remote+"/")
	if err != nil {
		return refs{}, err
	}
	r := refs{map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}}
	byPrefix := []struct {
		prefix string
		into   map[string]string
	}{
		{RefPrefix, r.local},
		{TrackingPrefix, r.fetched},
		{"refs/heads/", r.heads},
		{"refs/remotes/" + remote + "/", r.tracking},
	}
	for _, line := range strings.Split(out, "\n") {
		oid, ref, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		for _, p := range byPrefix {
			if name, ok := strings.CutPrefix(ref, p.prefix); ok {
				p.into[name] = oid
			}
		}
	}
	return r, nil
}

// readBlobs returns the content of each blob, leaving out whatever is missing,
// not a blob or too large.
func (s *Store) readBlobs(oids []string) (map[string][]byte, error) {
	blobs := map[string][]byte{}
	if len(oids) == 0 {
		return blobs, nil
	}
	out, err := s.git.Output(nil, strings.Join(oids, "\n")+"\n", "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	for out != "" {
		header, rest, ok := strings.Cut(out, "\n")
		if !ok {
			break
		}
		fields := strings.Fields(header)
		if len(fields) != 3 { // "<oid> missing"
			out = rest
			continue
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size+1 > len(rest) {
			return nil, fmt.Errorf("unexpected output of git cat-file: %q", header)
		}
		if fields[1] == "blob" && size <= maxBlob {
			blobs[fields[0]] = []byte(rest[:size])
		}
		out = rest[size+1:]
	}
	return blobs, nil
}

// hash writes the document for b, a branch of g, and returns its blob.
func (s *Store) hash(b *graph.Branch, g *graph.Graph) (string, error) {
	return s.git.RunWith(nil, string(encode(newEntry(b, g))), "hash-object", "-w", "--stdin")
}

// updateRefs points each ref at its blob; "" deletes the ref. A ref that cannot
// be changed does not keep the others from it.
func (s *Store) updateRefs(prefix string, changes map[string]string) error {
	failed := s.tryRefs(prefix, changes)
	var failures []error
	for _, name := range sortedKeys(failed) {
		failures = append(failures, errors.New(failed[name]))
	}
	return errors.Join(failures...)
}

// tryRefs is updateRefs, returning why for each name that failed. Deletions
// come first, so that a/b can replace a.
func (s *Store) tryRefs(prefix string, changes map[string]string) map[string]string {
	failed := map[string]string{}
	var deletes, updates []string
	line := map[string]string{}
	for _, name := range sortedKeys(changes) {
		if oid := changes[name]; oid == "" {
			deletes = append(deletes, name)
			line[name] = fmt.Sprintf("delete %s%s\n", prefix, name)
		} else {
			updates = append(updates, name)
			line[name] = fmt.Sprintf("update %s%s %s\n", prefix, name, oid)
		}
	}
	for _, names := range [][]string{deletes, updates} {
		var all strings.Builder
		for _, name := range names {
			all.WriteString(line[name])
		}
		if len(names) == 0 {
			continue
		}
		if _, err := s.git.Output(nil, all.String(), "update-ref", "--stdin"); err == nil {
			continue
		}
		// One bad ref fails them all; find it.
		for _, name := range names {
			if _, err := s.git.Output(nil, line[name], "update-ref", "--stdin"); err != nil {
				failed[name] = fmt.Sprintf("the stack metadata of '%s' could not be written, and will be by a later command: %s", name, gitReason(err))
			}
		}
	}
	return failed
}

// writeLocal makes the changes to the local metadata. One that cannot be made
// is recorded in synced, so that the next command makes it and nothing is
// published from the outdated ref meanwhile. It returns what to tell the user.
func (s *Store) writeLocal(changes map[string]string, synced map[string]agreed) []string {
	failed := s.tryRefs(RefPrefix, changes)
	var notices []string
	for _, name := range sortedKeys(changes) {
		a := synced[name]
		a.Pending = ""
		if why, ok := failed[name]; ok {
			notices = append(notices, why)
			if a.Pending = changes[name]; a.Pending == "" {
				a.Pending = pendingRemoval
			}
		}
		synced[name] = a
	}
	return notices
}

// resume applies the changes that could not be written before to r, and
// returns them to be tried again.
func (s *Store) resume(g *graph.Graph, r refs, synced map[string]agreed) (map[string]string, error) {
	changes := map[string]string{}
	for name, a := range synced {
		switch a.Pending {
		case "":
		case pendingRemoval:
			changes[name] = ""
			delete(r.local, name)
		default:
			oid := a.Pending
			if _, err := s.git.Run("cat-file", "-e", oid); err != nil {
				// Git cleaned up the blob, which no ref pointed at.
				b, ok := g.Branches[name]
				if !ok {
					continue
				}
				if oid, err = s.hash(b, g); err != nil {
					return nil, err
				}
			}
			changes[name] = oid
			r.local[name] = oid
		}
	}
	return changes, nil
}

// gitReason is the first line git printed for a failed command.
func gitReason(err error) string {
	_, out, ok := strings.Cut(err.Error(), "\nOutput: ")
	if !ok {
		out = err.Error()
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return line
}

// Save brings the local metadata in line with a change of the graph from
// before to after. Branches the change did not touch keep their metadata, so
// that only real edits have to be pushed.
//
// A clone that stopped publishing keeps its own metadata in line, so that what
// is edited meanwhile is known for an edit when it publishes again.
//
// Metadata that cannot be written does not fail it: the notices say so, and
// later commands try again.
func (s *Store) Save(before, after *graph.Graph) (notices []string, err error) {
	if !s.enabled && !s.published() {
		return nil, nil
	}
	r, err := s.readRefs()
	if err != nil {
		return nil, err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return nil, err
	}
	syncedBefore := maps.Clone(synced)
	changes, err := s.resume(after, r, synced)
	if err != nil {
		return nil, err
	}
	var removed []string
	if before != nil {
		for name := range before.Branches {
			if _, kept := after.Branches[name]; !kept && r.local[name] != "" {
				changes[name] = ""
				removed = append(removed, name)
			}
		}
	}
	for _, name := range removed {
		// Known to be on origin, so that its absence here reads as an edit and
		// not as metadata yet to come.
		if a := synced[name]; a.Meta == "" {
			a.Meta = r.fetched[name]
			synced[name] = a
		}
	}
	for name, b := range after.Branches {
		if r.branchless(name) {
			if r.local[name] != "" {
				changes[name] = ""
			}
			continue
		}
		if before != nil && r.local[name] != "" && before.Root == after.Root {
			if samePlace(before, after, name) {
				continue
			}
		}
		oid, err := s.hash(b, after)
		if err != nil {
			return nil, err
		}
		if oid != r.local[name] {
			changes[name] = oid
		}
		if a := synced[name]; behindOrigin(r.local[name], r.fetched[name], a) && before != nil {
			// A restack is not a decision about its place in the stack, and
			// neither is its parent leaving the stack.
			if was, ok := before.Branches[name]; ok && (was.Parent == b.Parent || leftStack(was.Parent, after)) {
				a.Meta = oid
				synced[name] = a
			}
		}
	}
	notices = s.writeLocal(changes, synced)
	if !maps.Equal(synced, syncedBefore) {
		err = s.saveSynced(synced)
	}
	return notices, err
}

// Snapshot returns a function that puts the local metadata and its records back
// as they are now, for a Save whose graph could not be stored.
func (s *Store) Snapshot() (restore func() error, err error) {
	if !s.enabled && !s.published() {
		return func() error { return nil }, nil
	}
	was, err := s.readRefs()
	if err != nil {
		return nil, err
	}
	recorded := s.published()
	synced, err := s.loadSynced()
	if err != nil {
		return nil, err
	}
	return func() error {
		is, err := s.readRefs()
		if err != nil {
			return err
		}
		changes := map[string]string{}
		for name := range is.local {
			changes[name] = "" // unless it was there
		}
		maps.Copy(changes, was.local)
		if err := s.updateRefs(RefPrefix, changes); err != nil {
			return err
		}
		if recorded {
			return s.saveSynced(synced)
		}
		if err := os.Remove(s.syncedPath()); !os.IsNotExist(err) {
			return err
		}
		return nil
	}, nil
}

// samePlace reports that a branch of after has nothing new to tell other clones.
func samePlace(before, after *graph.Graph, name string) bool {
	was, ok := before.Branches[name]
	is := after.Branches[name]
	return ok && was.Parent == is.Parent && was.BaseSHA == is.BaseSHA &&
		slices.Equal(before.RenamedFrom(name), after.RenamedFrom(name))
}

// leftStack reports that parent, which a branch was stacked on, is not in g.
func leftStack(parent string, g *graph.Graph) bool {
	_, in := g.Branches[parent]
	return !in && parent != g.Root
}

// agreed is what this clone and origin both had for a branch when they last
// had the same.
type agreed struct {
	// Meta is the metadata blob.
	Meta string `json:"meta,omitempty"`
	// Head is the branch's commit.
	Head string `json:"head,omitempty"`
	// Pending is the blob the local ref should have but could not be given, or
	// pendingRemoval.
	Pending string `json:"pending,omitempty"`
	// Parent is the parent in Meta, which may no longer be there to read.
	Parent string `json:"parent,omitempty"`
	// Stacked is set while the graph file has the branch. An earlier st changes
	// the file alone, so a branch missing from it was taken out by one.
	Stacked bool `json:"stacked,omitempty"`
	// Detached is set once the branch was taken out of its stack here, and on
	// origin.
	Detached bool `json:"detached,omitempty"`
}

const pendingRemoval = "-"

func (s *Store) syncedPath() string { return filepath.Join(s.gitDir, "stack", "synced.json") }

// published reports whether the clone ever had metadata of its own: writing any
// leaves a record, even an empty one.
func (s *Store) published() bool {
	_, err := os.Stat(s.syncedPath())
	return err == nil
}

func (s *Store) loadSynced() (map[string]agreed, error) {
	synced := map[string]agreed{}
	data, err := os.ReadFile(s.syncedPath())
	if os.IsNotExist(err) {
		return synced, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &synced); err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", s.syncedPath(), err)
	}
	return synced, nil
}

func (s *Store) saveSynced(synced map[string]agreed) error {
	for name, a := range synced {
		if a == (agreed{}) {
			delete(synced, name)
		}
	}
	data, err := json.MarshalIndent(synced, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.syncedPath()), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.syncedPath()), "synced-*.json")
	if err != nil {
		return err
	}
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr == nil && closeErr == nil {
		writeErr = os.Rename(tmp.Name(), s.syncedPath())
	}
	if writeErr != nil || closeErr != nil {
		os.Remove(tmp.Name())
		if writeErr == nil {
			writeErr = closeErr
		}
		return fmt.Errorf("failed to write %s: %w", s.syncedPath(), writeErr)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
