package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"tidegate/internal/signing"
)

const keepVersions = 5

// State is everything about one key that must survive a crash.
type State struct {
	Key        string `json:"key"`
	Generation int64  `json:"generation"`
	Rollout    int64  `json:"rollout"` // the rollout behind that generation, 0 for plain convergence
	// Trial is written before the switch and cleared after a verdict. If it is
	// present at startup, the version in it never proved itself.
	Trial *Trial `json:"trial,omitempty"`
	// Refused maps a digest to the rollout in which it failed here.
	Refused map[string]int64 `json:"refused,omitempty"`
	// Last is the newest outcome. It is reported again after a reconnect.
	Last   *Outcome `json:"last,omitempty"`
	Stable string   `json:"stable,omitempty"` // newest version the control plane confirmed
}

type Trial struct {
	Digest string `json:"digest"`
}

type Result string

const (
	Applied  Result = "APPLIED"
	Reverted Result = "REVERTED"
	Rejected Result = "REJECTED"
)

type Outcome struct {
	Digest     string `json:"digest"`
	Generation int64  `json:"generation"`
	Result     Result `json:"result"`
	Reason     string `json:"reason,omitempty"`
}

// disk is the directory of one key:
//
//	versions/<digest>        content
//	current -> versions/...  what the application reads
//	lkg     -> versions/...  last known good
//	state.json
type disk struct {
	dir string
	// step is called between durable steps, so tests can crash there.
	step func(string)
}

// DirName flattens a key into one directory name. Keys cannot contain "~", so
// two keys never share a directory.
func DirName(key string) string { return strings.ReplaceAll(key, "/", "~") }

func openDisk(root, env, key string) (*disk, error) {
	d := &disk{dir: filepath.Join(root, env, DirName(key)), step: func(string) {}}
	return d, os.MkdirAll(filepath.Join(d.dir, "versions"), 0o755)
}

func (d *disk) path(name string) string { return filepath.Join(d.dir, name) }

func (d *disk) loadState() (State, error) {
	var s State
	b, err := os.ReadFile(d.path("state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	} else if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

func (d *disk) saveState(s State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return d.writeFile("state.json", b)
}

// writeFile is atomic and durable: readers see the old or the new file, also
// after a power cut.
func (d *disk) writeFile(name string, data []byte) error {
	tmp := d.path(name + ".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, d.path(name)); err != nil {
		return err
	}
	return syncDir(filepath.Dir(d.path(name)))
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// verified reports whether a version is on disk with the right content.
func (d *disk) verified(digest string) bool {
	if !signing.ValidDigest(digest) {
		return false
	}
	b, err := os.ReadFile(d.path("versions/" + digest))
	return err == nil && signing.Digest(b) == digest
}

func (d *disk) saveVersion(digest string, data []byte) error {
	return d.writeFile("versions/"+digest, data)
}

// link returns the digest a symlink points at, or "".
func (d *disk) link(name string) string {
	t, err := os.Readlink(d.path(name))
	if err != nil {
		return ""
	}
	return filepath.Base(t)
}

// point switches a symlink atomically. An empty digest removes it.
func (d *disk) point(name, digest string) error {
	if digest == "" {
		if err := os.Remove(d.path(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDir(d.dir)
	}
	tmp := d.path(name + ".tmp")
	_ = os.Remove(tmp) // left over from a crash
	if err := os.Symlink("versions/"+digest, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, d.path(name)); err != nil {
		return err
	}
	return syncDir(d.dir)
}

// prune keeps the newest versions and never touches current or lkg.
func (d *disk) prune() error {
	entries, err := os.ReadDir(d.path("versions"))
	if err != nil {
		return err
	}
	type item struct {
		name string
		mod  int64
	}
	var items []item
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || e.Name() == d.link("current") || e.Name() == d.link("lkg") {
			continue
		}
		items = append(items, item{e.Name(), info.ModTime().UnixNano()})
	}
	slices.SortFunc(items, func(a, b item) int { return int(max(-1, min(1, b.mod-a.mod))) })
	for _, i := range items[min(len(items), keepVersions):] {
		if err := os.Remove(d.path("versions/" + i.name)); err != nil {
			return err
		}
	}
	return nil
}

// knownKeys lists keys that have state on disk, so they are protected even
// when the control plane cannot be reached.
func knownKeys(root, env string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, env))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var keys []string
	for _, e := range entries {
		s, err := (&disk{dir: filepath.Join(root, env, e.Name())}).loadState()
		if err != nil {
			return nil, fmt.Errorf("state of %s: %w", e.Name(), err)
		}
		if s.Key != "" {
			keys = append(keys, s.Key)
		}
	}
	return keys, nil
}
