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
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"golang.org/x/mod/sumdb/note"
	"golang.org/x/mod/sumdb/tlog"
)

// Rekor anchoring (spec §12.5): each daily anchor set puts the SHA-256 of
// a signed checkpoint into Rekor as a hashedrekord v0.0.1 entry signed with
// the anchor key. The request body is persisted before it is first sent,
// because ECDSA signatures differ per attempt and a fresh body would make a
// second Rekor entry; every retry resends the stored bytes.

const (
	rekorAPIVersion = "0.0.1"
	rekorKind       = "hashedrekord"
	// rekorReplyMaxBytes bounds a Rekor reply; rekorKeyMaxBytes its public key.
	rekorReplyMaxBytes = 1 << 20
	rekorKeyMaxBytes   = 64 << 10
	// rekorMaxBackoffHours caps the wait before a retry of a prepared anchor.
	rekorMaxBackoffHours = 24
	rekorEntriesPath     = "/api/v1/log/entries"
)

// rekorHashedRekord is a hashedrekord v0.0.1 entry. Its canonical JSON is
// the request body, the form Rekor stores and returns.
type rekorHashedRekord struct {
	APIVersion string                `json:"apiVersion"`
	Kind       string                `json:"kind"`
	Spec       rekorHashedRekordSpec `json:"spec"`
}

type rekorHashedRekordSpec struct {
	Data      rekorData      `json:"data"`
	Signature rekorSignature `json:"signature"`
}

type rekorData struct {
	Hash rekorHash `json:"hash"`
}

type rekorHash struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"value"`
}

type rekorSignature struct {
	// Content is the base64 ASN.1 ECDSA signature over the digest.
	Content   string         `json:"content"`
	PublicKey rekorPublicKey `json:"publicKey"`
}

type rekorPublicKey struct {
	// Content is the base64 of the PEM PKIX public key.
	Content string `json:"content"`
}

// rekorEntry is one entry of a Rekor reply ({uuid: entry}).
type rekorEntry struct {
	Body           string             `json:"body"`
	IntegratedTime int64              `json:"integratedTime"`
	LogID          string             `json:"logID"`
	LogIndex       int64              `json:"logIndex"`
	Verification   *rekorVerification `json:"verification"`
}

type rekorVerification struct {
	InclusionProof       *rekorInclusionProof `json:"inclusionProof"`
	SignedEntryTimestamp string               `json:"signedEntryTimestamp"`
}

type rekorInclusionProof struct {
	Checkpoint string   `json:"checkpoint"`
	Hashes     []string `json:"hashes"`
	LogIndex   int64    `json:"logIndex"`
	RootHash   string   `json:"rootHash"`
	TreeSize   int64    `json:"treeSize"`
}

// rekorSETPayload is what a signed entry timestamp signs, as RFC 8785
// canonical JSON, with the global log index.
type rekorSETPayload struct {
	Body           string `json:"body"`
	IntegratedTime int64  `json:"integratedTime"`
	LogID          string `json:"logID"`
	LogIndex       int64  `json:"logIndex"`
}

// RekorReceipt is the receipt of a confirmed Rekor anchor
// (fp_anchors.receipt): the entry, its signed entry timestamp, its
// inclusion proof with Rekor's signed checkpoint, Rekor's public key and
// the raw reply, enough to verify the anchor offline later.
type RekorReceipt struct {
	UUID string `json:"uuid"`
	// LogIndex is Rekor's global index; ShardLogIndex the index in the
	// shard the inclusion proof is about, whose tree id TreeID is.
	LogIndex          int64          `json:"log_index"`
	ShardLogIndex     int64          `json:"shard_log_index"`
	TreeID            string         `json:"tree_id"`
	IntegratedTime    int64          `json:"integrated_time"`
	LogID             string         `json:"log_id"`
	BodyB64           string         `json:"body_b64"`
	SETB64            string         `json:"set_b64"`
	Inclusion         RekorInclusion `json:"inclusion"`
	RekorPublicKeyPEM string         `json:"rekor_public_key_pem"`
	RawResponseB64    string         `json:"raw_response_b64"`
}

// RekorInclusion is the inclusion proof of a Rekor entry in its shard.
type RekorInclusion struct {
	Checkpoint string   `json:"checkpoint"`
	Hashes     []string `json:"hashes"`
	LogIndex   int64    `json:"log_index"`
	RootHash   string   `json:"root_hash"`
	TreeSize   int64    `json:"tree_size"`
}

// PrepareRekorAnchor stores the Rekor anchor of checkpoint cp at the Rekor
// instance url, prepared but not yet sent: the canonical hashedrekord body
// over SHA-256 of the signed checkpoint note, signed with the anchor key s.
// When the checkpoint already has an anchor at url, that row is returned
// unchanged and the new signature is dropped: a retry resends the stored
// body.
func PrepareRekorAnchor(cp *model.FpCheckpoint, s *AnchorSigner, url string) (*model.FpAnchor, error) {
	if cp == nil || s == nil {
		return nil, errors.New("fingerprint: a Rekor anchor needs a checkpoint and an anchor key")
	}
	digest := sha256.Sum256([]byte(cp.SignedNote))
	signature, err := ecdsa.SignASN1(rand.Reader, s.Key, digest[:])
	if err != nil {
		return nil, err
	}
	publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: s.PublicDER})
	body, err := CanonicalJSON(rekorHashedRekord{
		APIVersion: rekorAPIVersion,
		Kind:       rekorKind,
		Spec: rekorHashedRekordSpec{
			Data: rekorData{Hash: rekorHash{Algorithm: "sha256", Value: hex.EncodeToString(digest[:])}},
			Signature: rekorSignature{
				Content:   base64.StdEncoding.EncodeToString(signature),
				PublicKey: rekorPublicKey{Content: base64.StdEncoding.EncodeToString(publicPEM)},
			},
		},
	})
	if err != nil {
		return nil, err
	}
	now := CurrentDeps().Now().Unix()
	anchor := &model.FpAnchor{
		CheckpointSize: cp.TreeSize,
		Kind:           model.FpAnchorKindRekor,
		Target:         url,
		Status:         model.FpAnchorStatusPrepared,
		Digest:         hex.EncodeToString(digest[:]),
		RequestBody:    model.LongText(body),
		ExternalIndex:  -1,
		NextAttemptAt:  now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	created, err := model.CreateFpAnchor(anchor)
	if err != nil || created {
		return anchor, err
	}
	rows, err := model.ListFpAnchors(0, cp.TreeSize, 0)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Kind == model.FpAnchorKindRekor && row.Target == url {
			return model.GetFpAnchor(row.Id)
		}
	}
	return nil, fmt.Errorf("fingerprint: the Rekor anchor of checkpoint %d at %s was not stored", cp.TreeSize, url)
}

// SubmitRekorAnchor sends the prepared Rekor anchor a, verifies what Rekor
// returns and stores the outcome (the row and a are updated):
//   - 201, or 409 followed by a GET of its Location on the same host:
//     VerifyRekorReceipt against the anchor keys the log lists at the
//     checkpoint and the pinned log_rekor_log_id; confirmed, or failed with
//     the root notice rekor_failed when the entry does not verify;
//   - a transport error, 429 or 5xx: tried again after min(2^attempts, 24)
//     hours;
//   - any other status: failed with rekor_failed.
//
// Every request carries a 30 second deadline. Rekor's public key is fetched
// from {url}/api/v1/log/publicKey and used only when its SHA-256 is the
// pinned log id.
func SubmitRekorAnchor(ctx context.Context, a *model.FpAnchor) error {
	session := &rekorSession{logID: operation_setting.GetFingerprintSetting().LogRekorLogID}
	return session.submit(ctx, a)
}

// rekorSession submits Rekor anchors and keeps Rekor's public key per
// instance for one anchor task run.
type rekorSession struct {
	logID string
	keys  map[string]rekorLogKey
}

// rekorLogKey is a Rekor instance's public key and its PEM text.
type rekorLogKey struct {
	key *ecdsa.PublicKey
	pem string
}

// errRekorLogKeyMismatch: Rekor's public key is not the pinned log id.
var errRekorLogKeyMismatch = errors.New("fingerprint: the Rekor public key does not match log_rekor_log_id")

// publicKey returns the public key of the Rekor instance at base, fetched
// once per session. A key whose SHA-256 is not the pinned log id gives
// errRekorLogKeyMismatch; any other error is a failed fetch.
func (r *rekorSession) publicKey(ctx context.Context, base string) (rekorLogKey, error) {
	if key, ok := r.keys[base]; ok {
		return key, nil
	}
	reply, err := anchorFetch(ctx, http.MethodGet, base+"/api/v1/log/publicKey", nil, nil, rekorKeyMaxBytes)
	if err != nil {
		return rekorLogKey{}, err
	}
	if reply.Status != http.StatusOK {
		return rekorLogKey{}, &anchorStatusError{Status: reply.Status}
	}
	key, err := parseRekorPublicKey(string(reply.Body), r.logID)
	if err != nil {
		return rekorLogKey{}, err
	}
	if r.keys == nil {
		r.keys = map[string]rekorLogKey{}
	}
	r.keys[base] = rekorLogKey{key: key, pem: string(reply.Body)}
	return r.keys[base], nil
}

// parseRekorPublicKey parses Rekor's PEM ECDSA P-256 public key and checks
// that its log id, hex SHA-256 of the PKIX DER, is logID.
func parseRekorPublicKey(text, logID string) (*ecdsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errRekorLogKeyMismatch
	}
	sum := sha256.Sum256(block.Bytes)
	if hex.EncodeToString(sum[:]) != logID {
		return nil, errRekorLogKeyMismatch
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, errRekorLogKeyMismatch
	}
	key, ok := parsed.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errRekorLogKeyMismatch
	}
	return key, nil
}

// submit is SubmitRekorAnchor with the session's key cache.
func (r *rekorSession) submit(ctx context.Context, a *model.FpAnchor) error {
	if a.Kind != model.FpAnchorKindRekor || a.Status != model.FpAnchorStatusPrepared || a.RequestBody == "" {
		return fmt.Errorf("fingerprint: anchor %d is not a prepared Rekor anchor", a.Id)
	}
	digest, err := hex.DecodeString(a.Digest)
	if err != nil || len(digest) != sha256.Size {
		return fmt.Errorf("fingerprint: anchor %d has no SHA-256 digest", a.Id)
	}
	logKey, err := r.publicKey(ctx, a.Target)
	if errors.Is(err, errRekorLogKeyMismatch) {
		return failRekorAnchor(a, "log_key_mismatch", err)
	}
	if err != nil {
		return retryRekorAnchor(ctx, a, err)
	}
	reply, err := anchorFetch(ctx, http.MethodPost, a.Target+rekorEntriesPath,
		http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}, []byte(a.RequestBody), rekorReplyMaxBytes)
	if err != nil {
		return retryRekorAnchor(ctx, a, err)
	}
	if reply.Status == http.StatusConflict {
		// An equivalent entry exists (an earlier attempt reached Rekor):
		// read it from the Location Rekor names, on the same host only.
		location, err := rekorConflictLocation(a.Target, reply.Header.Get("Location"))
		if err != nil {
			return failRekorAnchor(a, "http_409", err)
		}
		if reply, err = anchorFetch(ctx, http.MethodGet, location, http.Header{"Accept": {"application/json"}}, nil, rekorReplyMaxBytes); err != nil {
			return retryRekorAnchor(ctx, a, err)
		}
		if reply.Status == http.StatusOK {
			reply.Status = http.StatusCreated
		}
	}
	switch {
	case reply.Status == http.StatusTooManyRequests || reply.Status >= 500:
		return retryRekorAnchor(ctx, a, &anchorStatusError{Status: reply.Status})
	case reply.Status != http.StatusCreated:
		return failRekorAnchor(a, fmt.Sprintf("http_%d", reply.Status), &anchorStatusError{Status: reply.Status})
	}

	receipt, err := decodeRekorReply(reply.Body, []byte(a.RequestBody), logKey.pem)
	if err != nil {
		return failRekorAnchor(a, "verification_failed", err)
	}
	_, keys, err := latestLogKeys(model.DB, a.CheckpointSize)
	if err != nil {
		return err
	}
	if err := VerifyRekorReceipt(receipt, [32]byte(digest), keys.AnchorKeys, r.logID); err != nil {
		return failRekorAnchor(a, "verification_failed", err)
	}
	text, err := common.Marshal(receipt)
	if err != nil {
		return err
	}
	fields := map[string]any{
		"status":         model.FpAnchorStatusConfirmed,
		"confirmed_at":   receipt.IntegratedTime,
		"external_id":    receipt.UUID,
		"external_index": receipt.LogIndex,
		"receipt":        model.LongText(text),
		"last_error":     "",
	}
	moved, err := model.UpdateFpAnchor(a.Id, model.FpAnchorStatusPrepared, fields)
	if err != nil || !moved {
		return err
	}
	a.Status, a.ConfirmedAt, a.ExternalID, a.ExternalIndex = model.FpAnchorStatusConfirmed, receipt.IntegratedTime, receipt.UUID, receipt.LogIndex
	a.Receipt, a.LastError = model.LongText(text), ""
	return nil
}

// rekorConflictLocation resolves the Location of a 409 against the Rekor
// instance base and accepts it only on the same https host, under the
// entries path.
func rekorConflictLocation(base, location string) (string, error) {
	baseURL, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(location)
	if err != nil || location == "" {
		return "", errors.New("fingerprint: Rekor answered 409 without a usable Location")
	}
	resolved := baseURL.ResolveReference(ref)
	if resolved.Scheme != "https" || !strings.EqualFold(resolved.Host, baseURL.Host) || resolved.User != nil ||
		!strings.HasPrefix(resolved.Path, rekorEntriesPath+"/") {
		return "", errors.New("fingerprint: Rekor answered 409 with a Location off its host")
	}
	return resolved.String(), nil
}

// retryRekorAnchor records a failed attempt of a: attempts+1, the next one
// after min(2^attempts, 24) hours. An attempt cut short by ctx is not
// counted.
func retryRekorAnchor(ctx context.Context, a *model.FpAnchor, cause error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	attempts := a.Attempts + 1
	next := CurrentDeps().Now().Unix() + int64(min(1<<min(attempts, 5), rekorMaxBackoffHours))*3600
	lastError := anchorFailureText(cause)
	moved, err := model.UpdateFpAnchor(a.Id, model.FpAnchorStatusPrepared, map[string]any{
		"attempts": attempts, "next_attempt_at": next, "last_error": lastError,
	})
	if err != nil || !moved {
		return err
	}
	a.Attempts, a.NextAttemptAt, a.LastError = attempts, next, lastError
	return nil
}

// failRekorAnchor marks a failed for good and sends the root notice
// rekor_failed with the failure class.
func failRekorAnchor(a *model.FpAnchor, class string, cause error) error {
	lastError := class
	if text := anchorFailureText(cause); text != class {
		lastError += ": " + text
	}
	moved, err := model.UpdateFpAnchor(a.Id, model.FpAnchorStatusPrepared, map[string]any{
		"status": model.FpAnchorStatusFailed, "last_error": lastError,
	})
	if err != nil || !moved {
		return err
	}
	a.Status, a.LastError = model.FpAnchorStatusFailed, lastError
	sendAnchorNotice(NoticeRekorFailed, anchorNoticeSubject(a.Id), map[string]any{"Id": a.Id, "Size": a.CheckpointSize, "Class": class})
	return nil
}

// decodeRekorReply decodes a Rekor reply holding one entry into a receipt
// and checks that the entry's body is requestBody.
func decodeRekorReply(raw, requestBody []byte, keyPEM string) (RekorReceipt, error) {
	var reply map[string]rekorEntry
	if err := common.Unmarshal(raw, &reply); err != nil {
		return RekorReceipt{}, fmt.Errorf("decode the Rekor reply: %w", err)
	}
	if len(reply) != 1 {
		return RekorReceipt{}, fmt.Errorf("the Rekor reply holds %d entries, not one", len(reply))
	}
	for uuid, entry := range reply {
		body, err := base64.StdEncoding.DecodeString(entry.Body)
		if err != nil || !bytes.Equal(body, requestBody) {
			return RekorReceipt{}, errors.New("Rekor returned an entry body that differs from the request")
		}
		if entry.Verification == nil || entry.Verification.InclusionProof == nil {
			return RekorReceipt{}, errors.New("Rekor returned an entry without an inclusion proof")
		}
		proof := entry.Verification.InclusionProof
		treeID := ""
		if len(uuid) == 80 {
			treeID = uuid[:16]
		}
		return RekorReceipt{
			UUID:           uuid,
			LogIndex:       entry.LogIndex,
			ShardLogIndex:  proof.LogIndex,
			TreeID:         treeID,
			IntegratedTime: entry.IntegratedTime,
			LogID:          entry.LogID,
			BodyB64:        entry.Body,
			SETB64:         entry.Verification.SignedEntryTimestamp,
			Inclusion: RekorInclusion{
				Checkpoint: proof.Checkpoint, Hashes: proof.Hashes, LogIndex: proof.LogIndex,
				RootHash: proof.RootHash, TreeSize: proof.TreeSize,
			},
			RekorPublicKeyPEM: keyPEM,
			RawResponseB64:    base64.StdEncoding.EncodeToString(raw),
		}, nil
	}
	return RekorReceipt{}, errors.New("the Rekor reply holds no entry")
}

// VerifyRekorReceipt checks a Rekor receipt offline:
//   - Rekor's public key is ECDSA P-256 and its SHA-256 is pinnedLogID,
//     which is also the entry's log id;
//   - the body is a hashedrekord v0.0.1 of digest whose signature verifies
//     with its public key, one of anchorKeys;
//   - the uuid ends with the entry's leaf hash, SHA-256(0x00 || body), and
//     the inclusion proof puts that leaf at the shard index of a tree whose
//     size and root Rekor's signed checkpoint states;
//   - the signed entry timestamp verifies over the canonical JSON of the
//     body, integrated time, log id and global log index.
func VerifyRekorReceipt(r RekorReceipt, digest [32]byte, anchorKeys []AnchorKey, pinnedLogID string) error {
	rekorKey, err := parseRekorPublicKey(r.RekorPublicKeyPEM, pinnedLogID)
	if err != nil {
		return err
	}
	if r.LogID != pinnedLogID {
		return errors.New("the Rekor entry is from another log")
	}
	body, err := base64.StdEncoding.DecodeString(r.BodyB64)
	if err != nil {
		return errors.New("the Rekor entry body is not base64")
	}
	if err := verifyRekorBody(body, digest, anchorKeys); err != nil {
		return err
	}

	leaf := tlog.RecordHash(body)
	uuid := strings.ToLower(r.UUID)
	if (len(uuid) != 64 && len(uuid) != 80) || !strings.HasSuffix(uuid, hex.EncodeToString(leaf[:])) {
		return errors.New("the Rekor uuid does not name the entry body")
	}
	proof := make(tlog.RecordProof, len(r.Inclusion.Hashes))
	for i, text := range r.Inclusion.Hashes {
		if proof[i], err = parseLogHash(text); err != nil {
			return errors.New("the Rekor inclusion proof is malformed")
		}
	}
	root, err := parseLogHash(r.Inclusion.RootHash)
	if err != nil {
		return errors.New("the Rekor inclusion proof is malformed")
	}
	if err := tlog.CheckRecord(proof, r.Inclusion.TreeSize, root, r.Inclusion.LogIndex, leaf); err != nil {
		return errors.New("the Rekor inclusion proof does not verify")
	}
	if err := verifyRekorCheckpoint(r.Inclusion.Checkpoint, rekorKey, r.Inclusion.TreeSize, root); err != nil {
		return err
	}

	payload, err := CanonicalJSON(rekorSETPayload{Body: r.BodyB64, IntegratedTime: r.IntegratedTime, LogID: r.LogID, LogIndex: r.LogIndex})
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

// verifyRekorBody checks that body is a hashedrekord v0.0.1 of digest whose
// signature verifies with its public key, which must be one of anchorKeys.
func verifyRekorBody(body []byte, digest [32]byte, anchorKeys []AnchorKey) error {
	var entry rekorHashedRekord
	if err := common.Unmarshal(body, &entry); err != nil {
		return errors.New("the Rekor entry body is not a hashedrekord")
	}
	hash := entry.Spec.Data.Hash
	if entry.APIVersion != rekorAPIVersion || entry.Kind != rekorKind || hash.Algorithm != "sha256" || hash.Value != hex.EncodeToString(digest[:]) {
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
	if !slices.ContainsFunc(anchorKeys, func(k AnchorKey) bool { return k.KeyID == hex.EncodeToString(keyID[:]) }) {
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

// verifyRekorCheckpoint opens Rekor's signed checkpoint note with Rekor's
// key and checks that it states size and root. The signature name is the
// host part of the checkpoint origin ("<host> - <tree id>").
func verifyRekorCheckpoint(checkpoint string, key *ecdsa.PublicKey, size int64, root tlog.Hash) error {
	origin, _, _ := strings.Cut(checkpoint, "\n")
	name, _, _ := strings.Cut(origin, " - ")
	verifier, err := newRekorNoteVerifier(name, key)
	if err != nil {
		return err
	}
	n, err := note.Open([]byte(checkpoint), note.VerifierList(verifier))
	if err != nil {
		return errors.New("the Rekor checkpoint signature does not verify")
	}
	lines := strings.SplitN(n.Text, "\n", 4)
	if len(lines) < 4 {
		return errors.New("the Rekor checkpoint is malformed")
	}
	checkpointSize, err := strconv.ParseInt(lines[1], 10, 64)
	if err != nil || checkpointSize != size || lines[2] != base64.StdEncoding.EncodeToString(root[:]) {
		return errors.New("the Rekor checkpoint does not state the inclusion proof's tree")
	}
	return nil
}

// rekorNoteVerifier verifies the ECDSA P-256 signatures of Rekor's signed
// notes: over SHA-256 of the note text, with key hash the first 4 bytes of
// SHA-256 of the PKIX DER.
type rekorNoteVerifier struct {
	name string
	hash uint32
	key  *ecdsa.PublicKey
}

func newRekorNoteVerifier(name string, key *ecdsa.PublicKey) (*rekorNoteVerifier, error) {
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(der)
	return &rekorNoteVerifier{name: name, hash: binary.BigEndian.Uint32(sum[:4]), key: key}, nil
}

func (v *rekorNoteVerifier) Name() string    { return v.name }
func (v *rekorNoteVerifier) KeyHash() uint32 { return v.hash }

func (v *rekorNoteVerifier) Verify(msg, sig []byte) bool {
	sum := sha256.Sum256(msg)
	return ecdsa.VerifyASN1(v.key, sum[:], sig)
}
