package stackmeta

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// fetchTimeout bounds the one fetch st makes without being asked.
const fetchTimeout = 20 * time.Second

// Setup makes 'git fetch' bring origin's metadata, and reports whether it had
// to change the configuration for that. Without an origin it does nothing. It narrows
// the refspec an earlier 'st graph share' left behind, which would fetch
// origin's metadata over this clone's own.
func (s *Store) Setup() (bool, error) {
	if !s.enabled {
		return false, nil
	}
	if _, err := s.git.Run("config", "--get", "remote."+remote+".url"); err != nil {
		return false, nil
	}
	key := "remote." + remote + ".fetch"
	has := map[string]bool{}
	out, _ := s.git.Run("config", "--get-all", key) // fails when there is none
	for _, line := range strings.Split(out, "\n") {
		has[strings.TrimSpace(line)] = true
	}
	if has[LegacyRefspec] {
		if err := s.dropMirrored(); err != nil {
			return false, err
		}
		if _, err := s.git.Run("config", "--fixed-value", "--unset-all", key, LegacyRefspec); err != nil {
			return false, err
		}
		if !has[GraphsRefspec] {
			if _, err := s.git.Run("config", "--add", key, GraphsRefspec); err != nil {
				return false, err
			}
		}
	}
	if has[Refspec] {
		return false, nil
	}
	if _, err := s.git.Run("config", "--add", key, Refspec); err != nil {
		return false, err
	}
	return true, nil
}

// dropMirrored removes the metadata that the legacy refspec fetched into this
// clone's own refs, where it would pass for an edit made here. What this clone
// has written is in its records or, for a branch of its graph, written again.
func (s *Store) dropMirrored() error {
	r, err := s.readRefs()
	if err != nil {
		return err
	}
	synced, err := s.loadSynced()
	if err != nil {
		return err
	}
	changes := map[string]string{}
	for name := range r.local {
		if _, known := synced[name]; !known {
			changes[name] = ""
		}
	}
	return s.updateRefs(RefPrefix, changes)
}

// FetchOnce fetches the metadata, and nothing else, from origin. It never asks
// for a password: it has no terminal, and gives up after fetchTimeout.
func (s *Store) FetchOnce() error {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "fetch", "--quiet", "--no-tags", remote, Refspec)
	cmd.Dir = s.git.RepoPath()
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=true", "SSH_ASKPASS_REQUIRE=never")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.WaitDelay = time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git fetch %s failed: %w\nOutput: %s", remote, err, out)
	}
	return nil
}
