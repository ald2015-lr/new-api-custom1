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

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/sumdb/note"
	"golang.org/x/mod/sumdb/tlog"
)

// checkpointView is a stored checkpoint as the log serves it.
type checkpointView struct {
	TreeSize   int64  `json:"tree_size"`
	RootHash   string `json:"root_hash"`
	SignedNote string `json:"signed_note"`
	CreatedAt  int64  `json:"created_at"`
}

// inclusionProofView proves an entry is in a tree.
type inclusionProofView struct {
	Index    int64    `json:"index"`
	TreeSize int64    `json:"tree_size"`
	LeafHash string   `json:"leaf_hash"`
	Hashes   []string `json:"hashes"`
}

// consistencyProofView proves a tree extends an older one.
type consistencyProofView struct {
	OldSize int64    `json:"old_size"`
	NewSize int64    `json:"new_size"`
	Hashes  []string `json:"hashes"`
}

// checkpoint is a parsed C2SP checkpoint: the signed note
// "<origin>\n<size>\n<base64 root>\n" and its signatures.
type checkpoint struct {
	Origin    string
	Size      int64
	Root      tlog.Hash
	Note      string
	CreatedAt int64
}

func (c checkpoint) rootHex() string { return hex.EncodeToString(c.Root[:]) }

// parseCheckpoint parses a served checkpoint; the size and root it states
// beside the note must be the note's.
func parseCheckpoint(v checkpointView) (checkpoint, error) {
	cp, err := parseCheckpointNote(v.SignedNote)
	if err != nil {
		return checkpoint{}, err
	}
	if v.TreeSize != cp.Size || !strings.EqualFold(v.RootHash, cp.rootHex()) {
		return checkpoint{}, fmt.Errorf("the checkpoint of size %d states another size or root than its signed note", v.TreeSize)
	}
	cp.CreatedAt = v.CreatedAt
	return cp, nil
}

// parseCheckpointNote parses the text of a signed checkpoint note, without
// checking its signatures.
func parseCheckpointNote(signed string) (checkpoint, error) {
	end := strings.Index(signed, "\n\n")
	if end < 0 {
		return checkpoint{}, errors.New("the checkpoint is not a signed note")
	}
	lines := strings.Split(signed[:end], "\n")
	if len(lines) < 3 {
		return checkpoint{}, errors.New("the checkpoint note needs an origin, a size and a root")
	}
	size, err := strconv.ParseInt(lines[1], 10, 64)
	if err != nil || size < 0 || lines[1] != strconv.FormatInt(size, 10) {
		return checkpoint{}, fmt.Errorf("the checkpoint size %q is malformed", lines[1])
	}
	raw, err := base64.StdEncoding.DecodeString(lines[2])
	if err != nil || len(raw) != tlog.HashSize {
		return checkpoint{}, errors.New("the checkpoint root is malformed")
	}
	cp := checkpoint{Origin: lines[0], Size: size, Note: signed}
	copy(cp.Root[:], raw)
	return cp, nil
}

// checkpointSigners opens the note with the verifier keys vkeys and returns
// the keys whose signatures verified. A note no key in vkeys signed, or one
// with a bad signature by a key in vkeys, is an error.
func checkpointSigners(cp checkpoint, vkeys []string) ([]string, error) {
	if len(vkeys) == 0 {
		return nil, errors.New("no log key is trusted")
	}
	verifiers := make([]note.Verifier, 0, len(vkeys))
	byID := map[string]string{}
	for _, vkey := range vkeys {
		v, err := note.NewVerifier(vkey)
		if err != nil {
			return nil, fmt.Errorf("the log key %q is malformed: %w", vkey, err)
		}
		if v.Name() != cp.Origin {
			continue
		}
		id := v.Name() + "+" + strconv.FormatUint(uint64(v.KeyHash()), 16)
		if _, seen := byID[id]; seen {
			continue
		}
		byID[id] = vkey
		verifiers = append(verifiers, v)
	}
	if len(verifiers) == 0 {
		return nil, fmt.Errorf("no trusted log key is named %s", cp.Origin)
	}
	n, err := note.Open([]byte(cp.Note), note.VerifierList(verifiers...))
	if err != nil {
		var invalid *note.InvalidSignatureError
		if errors.As(err, &invalid) {
			return nil, fmt.Errorf("the checkpoint of size %d carries an invalid signature by %s", cp.Size, invalid.Name)
		}
		return nil, fmt.Errorf("the checkpoint of size %d is not signed by a trusted log key", cp.Size)
	}
	var signers []string
	for _, sig := range n.Sigs {
		if vkey, ok := byID[sig.Name+"+"+strconv.FormatUint(uint64(sig.Hash), 16)]; ok {
			signers = append(signers, vkey)
		}
	}
	slices.Sort(signers)
	return slices.Compact(signers), nil
}

// parseHashes decodes hex hashes.
func parseHashes(texts []string) ([]tlog.Hash, error) {
	hashes := make([]tlog.Hash, len(texts))
	for i, text := range texts {
		h, err := parseHash(text)
		if err != nil {
			return nil, err
		}
		hashes[i] = h
	}
	return hashes, nil
}

// parseHash decodes one lower-case hex hash.
func parseHash(text string) (tlog.Hash, error) {
	var h tlog.Hash
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw) != tlog.HashSize || text != strings.ToLower(text) {
		return h, fmt.Errorf("%q is not a hex SHA-256 hash", text)
	}
	copy(h[:], raw)
	return h, nil
}

// checkConsistency checks the served proof that the tree (newSize,
// newRoot) extends the tree (oldSize, oldRoot).
func checkConsistency(p consistencyProofView, oldSize int64, oldRoot tlog.Hash, newSize int64, newRoot tlog.Hash) error {
	if p.OldSize != oldSize || p.NewSize != newSize {
		return fmt.Errorf("the server proved %d → %d instead of %d → %d", p.OldSize, p.NewSize, oldSize, newSize)
	}
	proof, err := parseHashes(p.Hashes)
	if err != nil {
		return fmt.Errorf("the consistency proof %d → %d is malformed: %w", oldSize, newSize, err)
	}
	if err := tlog.CheckTree(tlog.TreeProof(proof), newSize, newRoot, oldSize, oldRoot); err != nil {
		return fmt.Errorf("the tree of size %d is not consistent with the tree of size %d: %w", newSize, oldSize, err)
	}
	return nil
}

// checkInclusion checks the served proof that leaf is entry index of the
// tree (size, root).
func checkInclusion(p inclusionProofView, index, size int64, root, leaf tlog.Hash) error {
	if p.Index != index || p.TreeSize != size {
		return fmt.Errorf("the server proved entry %d in the tree of size %d instead of entry %d in size %d", p.Index, p.TreeSize, index, size)
	}
	proof, err := parseHashes(p.Hashes)
	if err != nil {
		return fmt.Errorf("the inclusion proof of entry %d is malformed: %w", index, err)
	}
	if err := tlog.CheckRecord(tlog.RecordProof(proof), size, root, index, leaf); err != nil {
		return fmt.Errorf("entry %d is not in the tree of size %d: %w", index, size, err)
	}
	return nil
}
