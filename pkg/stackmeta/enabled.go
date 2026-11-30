package stackmeta

import "github.com/cpave3/staccato/pkg/git"

// Setting is the git configuration that turns the metadata on. Read as git reads
// any setting, so a clone's own value counts for more than the global one.
const Setting = "staccato.publish"

// Enabled reports whether the clone publishes its stacks and takes those of
// other clones. Unless told to, it does neither: its Store reads and writes
// nothing, but for the local metadata of a clone that published before (see
// Store.Save).
func Enabled(r *git.Runner) bool {
	value, err := r.Run("config", "--type=bool", "--get", Setting)
	return err == nil && value == "true"
}

// Teardown makes 'git fetch' leave origin's metadata alone again.
func (s *Store) Teardown() error {
	if !s.git.HasFetchRefspec(Refspec) {
		return nil
	}
	_, err := s.git.Run("config", "--fixed-value", "--unset-all", "remote."+remote+".fetch", Refspec)
	return err
}
