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
package fingerprint

import (
	"fmt"

	"golang.org/x/mod/sumdb/tlog"
)

// LeafHash is the RFC 6962 leaf hash SHA-256(0x00 || b) of one Merkle leaf.
func LeafHash(b []byte) tlog.Hash {
	return tlog.RecordHash(b)
}

// MerkleRoot is the RFC 6962 Merkle tree hash of leaves in order, computed
// with the same tlog storage layout the transparency log uses. No leaves
// give SHA-256 of the empty string (RFC 6962 §2.1). tlog.Hash.String is
// base64; store roots as hex.EncodeToString(root[:]).
func MerkleRoot(leaves [][]byte) tlog.Hash {
	stored := make([]tlog.Hash, 0, tlog.StoredHashCount(int64(len(leaves))))
	reader := tlog.HashReaderFunc(func(indexes []int64) ([]tlog.Hash, error) {
		hashes := make([]tlog.Hash, len(indexes))
		for i, index := range indexes {
			if index < 0 || index >= int64(len(stored)) {
				return nil, fmt.Errorf("stored hash %d not written yet", index)
			}
			hashes[i] = stored[index]
		}
		return hashes, nil
	})
	for i, leaf := range leaves {
		hashes, err := tlog.StoredHashes(int64(i), leaf, reader)
		if err != nil {
			// tlog only reads hashes of records already written above.
			panic("fingerprint: tlog storage invariant broken: " + err.Error())
		}
		stored = append(stored, hashes...)
	}
	root, err := tlog.TreeHash(int64(len(leaves)), reader)
	if err != nil {
		panic("fingerprint: tlog storage invariant broken: " + err.Error())
	}
	return root
}
