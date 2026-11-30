package stackmeta

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
}

// NewStore returns the store of the clone whose common git directory is gitDir.
func NewStore(r *git.Runner, gitDir string) *Store {
	return &Store{git: r, gitDir: gitDir}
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

// hash writes the document for b and returns its blob.
func (s *Store) hash(b *graph.Branch, trunk string) (string, error) {
	return s.git.RunWith(nil, string(encode(b, trunk)), "hash-object", "-w", "--stdin")
}

// updateRefs points each ref at its blob; "" deletes the ref. Deletions come
// first, so that a/b can replace a.
func (s *Store) updateRefs(prefix string, changes map[string]string) error {
	var deletes, updates strings.Builder
	for _, name := range sortedKeys(changes) {
		if oid := changes[name]; oid == "" {
			fmt.Fprintf(&deletes, "delete %s%s\n", prefix, name)
		} else {
			fmt.Fprintf(&updates, "update %s%s %s\n", prefix, name, oid)
		}
	}
	for _, stdin := range []string{deletes.String(), updates.String()} {
		if stdin == "" {
			continue
		}
		if _, err := s.git.Output(nil, stdin, "update-ref", "--stdin"); err != nil {
			return fmt.Errorf("failed to write stack metadata: %w", err)
		}
	}
	return nil
}

// Save brings the local metadata in line with a change of the graph from
// before to after. Branches the change did not touch keep their metadata, so
// that only real edits have to be pushed.
func (s *Store) Save(before, after *graph.Graph) error {
	r, err := s.readRefs()
	if err != nil {
		return err
	}
	changes := map[string]string{}
	var removed []string
	if before != nil {
		for name := range before.Branches {
			if _, kept := after.Branches[name]; !kept && r.local[name] != "" {
				changes[name] = ""
				removed = append(removed, name)
			}
		}
	}
	if err := s.noteRemoved(removed, r); err != nil {
		return err
	}
	for name, b := range after.Branches {
		if before != nil && r.local[name] != "" && before.Root == after.Root {
			if was, ok := before.Branches[name]; ok && was.Parent == b.Parent && was.BaseSHA == b.BaseSHA {
				continue
			}
		}
		oid, err := s.hash(b, after.Root)
		if err != nil {
			return err
		}
		if oid != r.local[name] {
			changes[name] = oid
		}
	}
	return s.updateRefs(RefPrefix, changes)
}

// noteRemoved records that the removed branches were known to be on origin, so
// that their absence here reads as an edit and not as metadata yet to come.
func (s *Store) noteRemoved(names []string, r refs) error {
	if len(names) == 0 {
		return nil
	}
	synced, err := s.loadSynced()
	if err != nil {
		return err
	}
	changed := false
	for _, name := range names {
		if a := synced[name]; a.Meta == "" && r.fetched[name] != "" {
			a.Meta = r.fetched[name]
			synced[name] = a
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.saveSynced(synced)
}

// agreed is what this clone and origin both had for a branch when they last
// had the same.
type agreed struct {
	// Meta is the metadata blob.
	Meta string `json:"meta,omitempty"`
	// Head is the branch's commit.
	Head string `json:"head,omitempty"`
}

func (s *Store) syncedPath() string { return filepath.Join(s.gitDir, "stack", "synced.json") }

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
