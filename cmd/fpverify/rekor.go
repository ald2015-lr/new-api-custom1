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

// rekor.go verifies a Rekor anchor: a hashedrekord v0.0.1 entry over the
// SHA-256 of a signed checkpoint, signed with an anchor key the log lists,
// its inclusion in Rekor's tree under Rekor's signed checkpoint, and its
// signed entry timestamp. With --rekor-online the entry is fetched again
// and Rekor's newer tree is proved consistent with the stored one.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/sumdb/note"
	"golang.org/x/mod/sumdb/tlog"
)

// productionRekorLogID is the log id of the public Rekor instance
// (rekor.sigstore.dev): hex SHA-256 of its public key's PKIX DER.
const productionRekorLogID = "c0d23d6ad406973f9559f3ba2d1ca01f84147d8ffc5b8445c224f98b9591801d"

// rekorReceipt is the receipt of a confirmed Rekor anchor, as the log's
// anchors view serves it.
type rekorReceipt struct {
	UUID              string         `json:"uuid"`
	LogIndex          int64          `json:"log_index"`
	ShardLogIndex     int64          `json:"shard_log_index"`
	TreeID            string         `json:"tree_id"`
	IntegratedTime    int64          `json:"integrated_time"`
	LogID             string         `json:"log_id"`
	BodyB64           string         `json:"body_b64"`
	SETB64            string         `json:"set_b64"`
	Inclusion         rekorInclusion `json:"inclusion"`
	RekorPublicKeyPEM string         `json:"rekor_public_key_pem"`
	RawResponseB64    string         `json:"raw_response_b64"`
}

type rekorInclusion struct {
	Checkpoint string   `json:"checkpoint"`
	Hashes     []string `json:"hashes"`
	LogIndex   int64    `json:"log_index"`
	RootHash   string   `json:"root_hash"`
	TreeSize   int64    `json:"tree_size"`
}

// rekorHashedRekord is the part of a hashedrekord v0.0.1 body fpverify
// checks.
type rekorHashedRekord struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Spec       struct {
		Data struct {
			Hash struct {
				Algorithm string `json:"algorithm"`
				Value     string `json:"value"`
			} `json:"hash"`
		} `json:"data"`
		Signature struct {
			Content   string `json:"content"`
			PublicKey struct {
				Content string `json:"content"`
			} `json:"publicKey"`
		} `json:"signature"`
	} `json:"spec"`
}

// rekorSETPayload is what a signed entry timestamp signs, as RFC 8785
// canonical JSON, with the global log index.
type rekorSETPayload struct {
	Body           string `json:"body"`
	IntegratedTime int64  `json:"integratedTime"`
	LogID          string `json:"logID"`
	LogIndex       int64  `json:"logIndex"`
}

// rekorEntryReply is one entry of Rekor's {uuid: entry} replies.
type rekorEntryReply struct {
	Body           string `json:"body"`
	IntegratedTime int64  `json:"integratedTime"`
	LogID          string `json:"logID"`
	LogIndex       int64  `json:"logIndex"`
	Verification   *struct {
		InclusionProof *struct {
			Checkpoint string   `json:"checkpoint"`
			Hashes     []string `json:"hashes"`
			LogIndex   int64    `json:"logIndex"`
			RootHash   string   `json:"rootHash"`
			TreeSize   int64    `json:"treeSize"`
		} `json:"inclusionProof"`
		SignedEntryTimestamp string `json:"signedEntryTimestamp"`
	} `json:"verification"`
}

// rekorConsistencyReply is Rekor's consistency proof reply.
type rekorConsistencyReply struct {
	RootHash string   `json:"rootHash"`
	Hashes   []string `json:"hashes"`
}

// parseRekorKey parses Rekor's PEM ECDSA P-256 public key and checks that
// its log id, hex SHA-256 of the PKIX DER, is logID.
func parseRekorKey(text, logID string) (*ecdsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("the Rekor public key is not a PEM public key")
	}
	sum := sha256.Sum256(block.Bytes)
	if hex.EncodeToString(sum[:]) != logID {
		return nil, fmt.Errorf("the Rekor public key has log id %s, not %s", hex.EncodeToString(sum[:]), logID)
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the Rekor public key is malformed")
	}
	key, ok := parsed.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("the Rekor public key is not an ECDSA P-256 key")
	}
	return key, nil
}

// verifyRekorReceipt checks a Rekor receipt offline against the SHA-256
// digest of a signed checkpoint, the anchor key ids the log lists at that
// checkpoint and the Rekor log id in use.
func verifyRekorReceipt(r rekorReceipt, digest [32]byte, anchorKeyIDs []string, logID string) error {
	rekorKey, err := parseRekorKey(r.RekorPublicKeyPEM, logID)
	if err != nil {
		return err
	}
	if r.LogID != logID {
		return fmt.Errorf("the Rekor entry is in log %s, not %s", r.LogID, logID)
	}
	body, err := base64.StdEncoding.DecodeString(r.BodyB64)
	if err != nil {
		return errors.New("the Rekor entry body is not base64")
	}
	if err := verifyHashedRekord(body, digest, anchorKeyIDs); err != nil {
		return err
	}
	leaf := tlog.RecordHash(body)
	uuid := strings.ToLower(r.UUID)
	if (len(uuid) != 64 && len(uuid) != 80) || !strings.HasSuffix(uuid, hex.EncodeToString(leaf[:])) {
		return errors.New("the Rekor uuid does not name the entry body")
	}
	if r.ShardLogIndex != r.Inclusion.LogIndex {
		return errors.New("the Rekor receipt names two shard indexes")
	}
	proof, err := parseHashes(r.Inclusion.Hashes)
	if err != nil {
		return errors.New("the Rekor inclusion proof is malformed")
	}
	root, err := parseHash(r.Inclusion.RootHash)
	if err != nil {
		return errors.New("the Rekor inclusion proof is malformed")
	}
	if err := tlog.CheckRecord(tlog.RecordProof(proof), r.Inclusion.TreeSize, root, r.Inclusion.LogIndex, leaf); err != nil {
		return errors.New("the Rekor inclusion proof does not verify")
	}
	if err := verifyRekorCheckpoint(r.Inclusion.Checkpoint, rekorKey, r.Inclusion.TreeSize, root); err != nil {
		return err
	}
	payload, err := canonicalJSON(rekorSETPayload{Body: r.BodyB64, IntegratedTime: r.IntegratedTime, LogID: r.LogID, LogIndex: r.LogIndex})
	if err != nil {
		return err
	}
	set, err := base64.StdEncoding.DecodeString(r.SETB64)
	payloadHash := sha256.Sum256(payload)
	if err != nil || !ecdsa.VerifyASN1(rekorKey, payloadHash[:], set) {
		return errors.New("the Rekor signed entry timestamp does not verify")
	}
	return nil
}

// verifyHashedRekord checks that body is a hashedrekord v0.0.1 of digest
// signed by one of the anchor keys.
func verifyHashedRekord(body []byte, digest [32]byte, anchorKeyIDs []string) error {
	var entry rekorHashedRekord
	if err := decodeJSON(body, &entry); err != nil {
		return errors.New("the Rekor entry body is not a hashedrekord")
	}
	hash := entry.Spec.Data.Hash
	if entry.APIVersion != "0.0.1" || entry.Kind != "hashedrekord" || hash.Algorithm != "sha256" || hash.Value != hex.EncodeToString(digest[:]) {
		return errors.New("the Rekor entry is not a hashedrekord of the checkpoint digest")
	}
	publicPEM, err := base64.StdEncoding.DecodeString(entry.Spec.Signature.PublicKey.Content)
	if err != nil {
		return errors.New("the Rekor entry's public key is malformed")
	}
	block, _ := pem.Decode(publicPEM)
	if block == nil || block.Type != "PUBLIC KEY" {
		return errors.New("the Rekor entry's public key is malformed")
	}
	keyID := sha256.Sum256(block.Bytes)
	if !slices.Contains(anchorKeyIDs, hex.EncodeToString(keyID[:])) {
		return errors.New("the Rekor entry is signed by a key the log does not list at this checkpoint")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return errors.New("the Rekor entry's public key is malformed")
	}
	key, ok := parsed.(*ecdsa.PublicKey)
	signature, sigErr := base64.StdEncoding.DecodeString(entry.Spec.Signature.Content)
	if !ok || sigErr != nil || !ecdsa.VerifyASN1(key, digest[:], signature) {
		return errors.New("the Rekor entry's signature does not verify")
	}
	return nil
}

// verifyRekorCheckpoint opens Rekor's signed checkpoint with Rekor's key
// and checks that it states size and root. The signature name is the host
// part of the origin "<host> - <tree id>".
func verifyRekorCheckpoint(checkpointText string, key *ecdsa.PublicKey, size int64, root tlog.Hash) error {
	origin, _, _ := strings.Cut(checkpointText, "\n")
	name, _, _ := strings.Cut(origin, " - ")
	verifier, err := newRekorVerifier(name, key)
	if err != nil {
		return err
	}
	n, err := note.Open([]byte(checkpointText), note.VerifierList(verifier))
	if err != nil {
		return errors.New("the Rekor checkpoint signature does not verify")
	}
	lines := strings.SplitN(n.Text, "\n", 4)
	if len(lines) < 4 {
		return errors.New("the Rekor checkpoint is malformed")
	}
	stated, err := strconv.ParseInt(lines[1], 10, 64)
	if err != nil || stated != size || lines[2] != base64.StdEncoding.EncodeToString(root[:]) {
		return errors.New("the Rekor checkpoint does not state the inclusion proof's tree")
	}
	return nil
}

// rekorVerifier verifies Rekor's signed notes: ECDSA P-256 over SHA-256
// of the note text, key hash the first 4 bytes of SHA-256 of the PKIX DER.
type rekorVerifier struct {
	name string
	hash uint32
	key  *ecdsa.PublicKey
}

func newRekorVerifier(name string, key *ecdsa.PublicKey) (*rekorVerifier, error) {
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(der)
	return &rekorVerifier{name: name, hash: binary.BigEndian.Uint32(sum[:4]), key: key}, nil
}

func (v *rekorVerifier) Name() string    { return v.name }
func (v *rekorVerifier) KeyHash() uint32 { return v.hash }

func (v *rekorVerifier) Verify(msg, sig []byte) bool {
	sum := sha256.Sum256(msg)
	return ecdsa.VerifyASN1(v.key, sum[:], sig)
}

// receiptFromReply builds a receipt from a Rekor {uuid: entry} reply, with
// the stored receipt's Rekor key.
func receiptFromReply(raw []byte, keyPEM string) (rekorReceipt, error) {
	var reply map[string]rekorEntryReply
	if err := decodeJSON(raw, &reply); err != nil {
		return rekorReceipt{}, fmt.Errorf("the Rekor reply does not decode: %w", err)
	}
	if len(reply) != 1 {
		return rekorReceipt{}, fmt.Errorf("the Rekor reply holds %d entries, not one", len(reply))
	}
	for uuid, entry := range reply {
		if entry.Verification == nil || entry.Verification.InclusionProof == nil {
			return rekorReceipt{}, errors.New("the Rekor reply has no inclusion proof")
		}
		proof := entry.Verification.InclusionProof
		r := rekorReceipt{
			UUID: uuid, LogIndex: entry.LogIndex, ShardLogIndex: proof.LogIndex, IntegratedTime: entry.IntegratedTime,
			LogID: entry.LogID, BodyB64: entry.Body, SETB64: entry.Verification.SignedEntryTimestamp,
			Inclusion: rekorInclusion{Checkpoint: proof.Checkpoint, Hashes: proof.Hashes, LogIndex: proof.LogIndex,
				RootHash: proof.RootHash, TreeSize: proof.TreeSize},
			RekorPublicKeyPEM: keyPEM,
		}
		if len(uuid) == 80 {
			r.TreeID = uuid[:16]
		}
		return r, nil
	}
	return rekorReceipt{}, errors.New("the Rekor reply holds no entry")
}

// checkRekorOnline fetches the anchored entry from the Rekor instance at
// target again, verifies it as the stored receipt, and proves Rekor's
// current tree consistent with the stored receipt's tree.
func checkRekorOnline(ctx context.Context, f *fetcher, target string, stored rekorReceipt, digest [32]byte, anchorKeyIDs []string, logID string) (string, error) {
	base := strings.TrimRight(target, "/")
	raw, err := f.get(ctx, base+"/api/v1/log/entries/"+url.PathEscape(stored.UUID))
	if err != nil {
		return "", err
	}
	fresh, err := receiptFromReply(raw, stored.RekorPublicKeyPEM)
	if err != nil {
		return "", err
	}
	if err := verifyRekorReceipt(fresh, digest, anchorKeyIDs, logID); err != nil {
		return "", fmt.Errorf("the entry Rekor serves now: %w", err)
	}
	if fresh.BodyB64 != stored.BodyB64 || fresh.LogIndex != stored.LogIndex || fresh.IntegratedTime != stored.IntegratedTime ||
		!strings.EqualFold(fresh.UUID, stored.UUID) {
		return "", errors.New("the entry Rekor serves now differs from the stored receipt")
	}
	storedRoot, err := parseHash(stored.Inclusion.RootHash)
	if err != nil {
		return "", errors.New("the stored Rekor inclusion proof is malformed")
	}
	freshRoot, _ := parseHash(fresh.Inclusion.RootHash)
	switch {
	case fresh.Inclusion.TreeSize < stored.Inclusion.TreeSize:
		return "", fmt.Errorf("Rekor's tree shrank from %d to %d entries", stored.Inclusion.TreeSize, fresh.Inclusion.TreeSize)
	case fresh.Inclusion.TreeSize == stored.Inclusion.TreeSize:
		if freshRoot != storedRoot {
			return "", fmt.Errorf("Rekor states two roots for its tree of size %d", fresh.Inclusion.TreeSize)
		}
		return fmt.Sprintf("Rekor still serves the entry in its tree of size %d", fresh.Inclusion.TreeSize), nil
	}
	query := url.Values{}
	query.Set("firstSize", itoa(stored.Inclusion.TreeSize))
	query.Set("lastSize", itoa(fresh.Inclusion.TreeSize))
	if stored.TreeID != "" {
		if id, ok := new(big.Int).SetString(stored.TreeID, 16); ok {
			query.Set("treeID", id.String())
		}
	}
	raw, err = f.get(ctx, base+"/api/v1/log/proof?"+query.Encode())
	if err != nil {
		return "", err
	}
	var consistency rekorConsistencyReply
	if err := decodeJSON(raw, &consistency); err != nil {
		return "", incompletef("the Rekor consistency proof does not decode: %s", err.Error())
	}
	proof, err := parseHashes(consistency.Hashes)
	if err != nil || !strings.EqualFold(consistency.RootHash, fresh.Inclusion.RootHash) {
		return "", errors.New("the Rekor consistency proof is malformed or for another tree")
	}
	if err := tlog.CheckTree(tlog.TreeProof(proof), fresh.Inclusion.TreeSize, freshRoot, stored.Inclusion.TreeSize, storedRoot); err != nil {
		return "", fmt.Errorf("Rekor's tree of size %d is not consistent with the stored tree of size %d", fresh.Inclusion.TreeSize, stored.Inclusion.TreeSize)
	}
	return fmt.Sprintf("Rekor's tree of size %d is consistent with the stored tree of size %d", fresh.Inclusion.TreeSize, stored.Inclusion.TreeSize), nil
}

// rawResponseMatches reports whether the receipt's raw Rekor reply holds
// the receipt's entry.
func rawResponseMatches(r rekorReceipt) bool {
	raw, err := base64.StdEncoding.DecodeString(r.RawResponseB64)
	if err != nil {
		return false
	}
	fromRaw, err := receiptFromReply(raw, r.RekorPublicKeyPEM)
	if err != nil {
		return false
	}
	return fromRaw.UUID == r.UUID && fromRaw.BodyB64 == r.BodyB64 && fromRaw.LogIndex == r.LogIndex &&
		fromRaw.IntegratedTime == r.IntegratedTime && fromRaw.SETB64 == r.SETB64 && fromRaw.LogID == r.LogID
}
