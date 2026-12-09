/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/

package main

// trust.go keeps what fpverify trusts between runs (the trust state file)
// and walks the log's keys entries from the trusted keys to the keys that
// sign the latest checkpoint.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/sumdb/note"
)

const trustStateVersion = 1

// errKeyChangeUnverified is the failure of a key change no trusted key
// vouched for.
var errKeyChangeUnverified = errors.New("log key changed without a checkpoint signed by a trusted key; re-pin with --vkey after out-of-band confirmation")

// keyRange is a key and the log indexes of the keys entries that listed it
// (FromLogIndex, -1 for a pinned key) and dropped it (ToLogIndex, -1 while
// listed). It is trusted on checkpoints of tree sizes s with
// FromLogIndex < s, and s <= ToLogIndex once dropped: the keys of a tree are
// those of the newest keys entry inside it.
type keyRange struct {
	Key          string `json:"key"`
	FromLogIndex int64  `json:"from_log_index"`
	ToLogIndex   int64  `json:"to_log_index"`
}

func (k keyRange) trustedAt(size int64) bool {
	return k.FromLogIndex < size && (k.ToLogIndex < 0 || size <= k.ToLogIndex)
}

// savedCheckpoint is the last verified checkpoint.
type savedCheckpoint struct {
	Size int64  `json:"size"`
	Root string `json:"root"`
	Note string `json:"note"`
}

// trustState is the trust state file.
type trustState struct {
	Version int    `json:"version"`
	Origin  string `json:"origin"`
	// LogKeys are the log verifier keys, AnchorKeys the anchor key ids.
	LogKeys    []keyRange `json:"log_keys"`
	AnchorKeys []keyRange `json:"anchor_keys"`
	// KeysThrough is where the next run's walk of keys entries starts:
	// every keys entry with a smaller index has been applied.
	KeysThrough int64 `json:"keys_through"`
	// Rekor is the Rekor instance the genesis keys entry names.
	Rekor      *rekorTarget     `json:"rekor,omitempty"`
	Checkpoint *savedCheckpoint `json:"checkpoint,omitempty"`
	// LastAnchoredSize is the largest checkpoint with a verified anchor,
	// LastAnchoredDay the latest UTC day (days since the Unix epoch) a
	// verified anchor was made on: --anchors new starts after both.
	LastAnchoredSize int64 `json:"last_anchored_size"`
	LastAnchoredDay  int64 `json:"last_anchored_day"`
}

// openKeys returns the keys of ranges still listed.
func openKeys(ranges []keyRange) []string {
	var keys []string
	for _, r := range ranges {
		if r.ToLogIndex < 0 {
			keys = append(keys, r.Key)
		}
	}
	return keys
}

// keysAt returns the keys of ranges trusted at a tree size.
func keysAt(ranges []keyRange, size int64) []string {
	var keys []string
	for _, r := range ranges {
		if r.trustedAt(size) {
			keys = append(keys, r.Key)
		}
	}
	return keys
}

// applyKeys records a keys entry at index listing keys: listed keys not
// open are opened, open keys not listed are closed.
func applyKeys(ranges []keyRange, index int64, keys []string) []keyRange {
	for i := range ranges {
		if ranges[i].ToLogIndex < 0 && !slices.Contains(keys, ranges[i].Key) {
			ranges[i].ToLogIndex = index
		}
	}
	for _, key := range keys {
		if !slices.Contains(openKeys(ranges), key) {
			ranges = append(ranges, keyRange{Key: key, FromLogIndex: index, ToLogIndex: -1})
		}
	}
	return ranges
}

// pinKeys makes pinned the only open log keys, from now on: open keys not
// pinned are closed at the state's walk position.
func (s *trustState) pinKeys(pinned []string) {
	for i := range s.LogKeys {
		if s.LogKeys[i].ToLogIndex < 0 && !slices.Contains(pinned, s.LogKeys[i].Key) {
			s.LogKeys[i].ToLogIndex = s.KeysThrough
		}
	}
	for _, key := range pinned {
		if !slices.Contains(openKeys(s.LogKeys), key) {
			s.LogKeys = append(s.LogKeys, keyRange{Key: key, FromLogIndex: s.KeysThrough - 1, ToLogIndex: -1})
		}
	}
}

// vkeyName returns the name of a note verifier key.
func vkeyName(vkey string) (string, error) {
	v, err := note.NewVerifier(vkey)
	if err != nil {
		return "", fmt.Errorf("the log key %q is malformed: %w", vkey, err)
	}
	return v.Name(), nil
}

// defaultStatePath is $XDG_CONFIG_HOME/fpverify/<origin>.json, with '/'
// and anything but letters, digits, '.', '-' and '_' in the origin
// replaced by '_'.
func defaultStatePath(getenv func(string) string, origin string) (string, error) {
	dir := getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home := getenv("HOME")
		if home == "" {
			return "", errors.New("neither XDG_CONFIG_HOME nor HOME is set; pass --state")
		}
		dir = filepath.Join(home, ".config")
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, origin)
	if strings.Trim(name, ".") == "" {
		return "", fmt.Errorf("the origin %q gives no state file name; pass --state", origin)
	}
	return filepath.Join(dir, "fpverify", name+".json"), nil
}

// loadTrustState reads the state file at path, or returns nil when there
// is none.
func loadTrustState(path string) (*trustState, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s trustState
	if err := decodeJSONStrict(data, &s); err != nil {
		return nil, fmt.Errorf("the trust state %s does not decode: %w", path, err)
	}
	if s.Version != trustStateVersion {
		return nil, fmt.Errorf("the trust state %s has version %d, not %d", path, s.Version, trustStateVersion)
	}
	return &s, nil
}

// saveTrustState writes the state file atomically (a temporary file in the
// same directory, renamed), mode 0600.
func saveTrustState(path string, s *trustState) error {
	s.Version = trustStateVersion
	data, err := encodeJSONIndent(s)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".fpverify-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// walkKeys applies the keys entries in [state.KeysThrough, cp.Size) to the
// state (step 2 of verify-log). Each entry r must be vouched for by a
// checkpoint C of a tree larger than r that a key trusted before r, or a
// key pinned on this run, signed: the latest checkpoint when it is,
// otherwise the first stored checkpoint after r that is. A pin is the
// user's out-of-band trust in the current tree, so it also vouches for a
// rotation no old key signed for (a compromised key). r is proved included
// in C and C consistent with the latest checkpoint (checkSaved then ties
// that one to the saved checkpoint), and r's keys replace the trusted
// ones. The latest checkpoint must then be signed by the keys trusted at
// its size.
func (v *verifier) walkKeys(ctx context.Context) error {
	st, cp := v.state, v.cp
	var applied int
	// changed is whether a keys entry after genesis changed the trusted
	// log keys: only then can a bad latest signature be a key change.
	changed := false
	if st.KeysThrough < cp.Size {
		var keysEntries []*logEntry
		err := v.listEntries(ctx, st.KeysThrough, cp.Size, typeKeys, "", func(e *logEntry) error {
			keysEntries = append(keysEntries, e)
			return nil
		})
		if err != nil {
			return err
		}
		for _, r := range keysEntries {
			body, err := checkKeysEntry(r, v.origin)
			if err != nil {
				return err
			}
			trusted := openKeys(st.LogKeys)
			voucher, err := v.voucher(ctx, r.Index, slices.Concat(trusted, v.pinned))
			if err != nil {
				return err
			}
			if err := v.proveIncludedIn(ctx, r, voucher); err != nil {
				return err
			}
			if r.Index > 0 && !sameKeySet(trusted, body.LogVerifierKeys) {
				changed = true
			}
			st.LogKeys = applyKeys(st.LogKeys, r.Index, body.LogVerifierKeys)
			anchorIDs := make([]string, len(body.AnchorKeys))
			for i, k := range body.AnchorKeys {
				anchorIDs[i] = k.KeyID
			}
			st.AnchorKeys = applyKeys(st.AnchorKeys, r.Index, anchorIDs)
			if r.Index == 0 {
				st.Rekor = body.Rekor
			}
			v.keysSeen = append(v.keysSeen, r.Index)
			applied++
		}
	}
	signers, err := checkpointSigners(cp, keysAt(st.LogKeys, cp.Size))
	if err != nil {
		if changed {
			return fmt.Errorf("%w (%s)", errKeyChangeUnverified, err.Error())
		}
		return err
	}
	st.KeysThrough = max(st.KeysThrough, cp.Size)
	v.rep.ok("checkpoint signature", "signed by %s; %d keys entries applied", strings.Join(signers, ", "), applied)
	return nil
}

// sameKeySet reports whether a and b hold the same keys.
func sameKeySet(a, b []string) bool {
	return !slices.ContainsFunc(a, func(k string) bool { return !slices.Contains(b, k) }) &&
		!slices.ContainsFunc(b, func(k string) bool { return !slices.Contains(a, k) })
}

// voucher finds the checkpoint that vouches for the keys entry at index: a
// checkpoint of a tree larger than index signed by one of trusted, proved
// consistent with the latest checkpoint.
func (v *verifier) voucher(ctx context.Context, index int64, trusted []string) (checkpoint, error) {
	if _, err := checkpointSigners(v.cp, trusted); err == nil {
		return v.cp, nil
	}
	after := index
	for after < v.cp.Size {
		var views []checkpointView
		if err := v.f.api(ctx, "/checkpoints", queryOf("after_size", itoa(after), "limit", "200"), &views); err != nil {
			return checkpoint{}, err
		}
		if len(views) == 0 {
			break
		}
		for _, view := range views {
			if view.TreeSize <= after {
				return checkpoint{}, incompletef("the checkpoints after size %d are not in ascending order", after)
			}
			after = view.TreeSize
			if view.TreeSize > v.cp.Size {
				break
			}
			c, err := parseCheckpoint(view)
			if err != nil || c.Origin != v.origin {
				continue
			}
			if _, err := checkpointSigners(c, trusted); err != nil {
				continue
			}
			if err := v.consistent(ctx, c.Size, c.Root, v.cp.Size, v.cp.Root); err != nil {
				return checkpoint{}, err
			}
			return c, nil
		}
	}
	return checkpoint{}, errKeyChangeUnverified
}
