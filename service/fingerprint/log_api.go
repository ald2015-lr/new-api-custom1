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
	"cmp"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"gorm.io/gorm"
)

// The read functions behind the public /api/fingerprints/log endpoints and
// the admin log endpoints. Everything they return is public by
// construction: entries hold no secret, anchors leave out their request
// bodies and errors, and key views hold public keys only.

const (
	// LogEntriesMaxRange bounds to − from of one entries request.
	LogEntriesMaxRange = 1000
	// LogEntriesMaxBytes bounds the canonical JSON of one entries response.
	LogEntriesMaxBytes = 4 << 20
	// LogListMaxLimit bounds the checkpoints and anchors of one request.
	LogListMaxLimit = 200
)

// LogCheckpointView is a stored checkpoint.
type LogCheckpointView struct {
	TreeSize   int64  `json:"tree_size"`
	RootHash   string `json:"root_hash"`
	SignedNote string `json:"signed_note"`
	CreatedAt  int64  `json:"created_at"`
}

func newLogCheckpointView(c *model.FpCheckpoint) LogCheckpointView {
	return LogCheckpointView{TreeSize: c.TreeSize, RootHash: c.RootHash, SignedNote: c.SignedNote, CreatedAt: c.CreatedAt}
}

// GetLogCheckpoint returns the latest checkpoint: ErrLogNotInitialized
// before genesis, a request to wait when the log has none yet.
func GetLogCheckpoint() (LogCheckpointView, error) {
	latest, err := model.GetLatestFpCheckpoint()
	if err != nil {
		return LogCheckpointView{}, err
	}
	if latest != nil {
		return newLogCheckpointView(latest), nil
	}
	initialized, err := LogInitialized()
	if err != nil {
		return LogCheckpointView{}, err
	}
	if !initialized {
		return LogCheckpointView{}, ErrLogNotInitialized
	}
	return LogCheckpointView{}, common.NewMessage("Wait for the next transparency log checkpoint")
}

// GetLogCheckpointBySize returns the checkpoint of the tree of size size.
func GetLogCheckpointBySize(size int64) (LogCheckpointView, error) {
	c, err := model.GetFpCheckpoint(size)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return LogCheckpointView{}, common.NewMessage("Checkpoint {{size}} was not found", map[string]any{"size": size})
	}
	if err != nil {
		return LogCheckpointView{}, err
	}
	return newLogCheckpointView(c), nil
}

// ListLogCheckpoints returns the checkpoints of trees larger than afterSize,
// smallest first, at most limit (1..200, default 200).
func ListLogCheckpoints(afterSize int64, limit int) ([]LogCheckpointView, error) {
	if limit <= 0 || limit > LogListMaxLimit {
		limit = LogListMaxLimit
	}
	rows, err := model.ListFpCheckpoints(afterSize, limit)
	if err != nil {
		return nil, err
	}
	views := make([]LogCheckpointView, len(rows))
	for i := range rows {
		views[i] = newLogCheckpointView(&rows[i])
	}
	return views, nil
}

// LogEntryView is one entry with its exact canonical bytes.
type LogEntryView struct {
	Index         int64  `json:"index"`
	Type          string `json:"type"`
	LeafHash      string `json:"leaf_hash"`
	CanonicalJSON string `json:"canonical_json"`
	CreatedAt     int64  `json:"created_at"`
}

func newLogEntryView(e *model.FpLogEntry) LogEntryView {
	return LogEntryView{Index: e.LogIndex, Type: e.Type, LeafHash: e.LeafHash, CanonicalJSON: string(e.CanonicalJSON), CreatedAt: e.CreatedAt}
}

// LogEntriesQuery selects entries with index in [From, To); To 0 means
// From+1000 or the tree size, whichever is smaller. Empty strings match
// everything.
type LogEntriesQuery struct {
	From    int64
	To      int64
	Type    string
	Subject string
	Model   string
}

// LogEntriesPage is a page of entries. NextFrom is where the next request
// starts when the page stopped early at 4 MiB, otherwise -1; TreeSize is the
// committed size the page was read against.
type LogEntriesPage struct {
	Entries  []LogEntryView `json:"entries"`
	NextFrom int64          `json:"next_from"`
	TreeSize int64          `json:"tree_size"`
}

// ListLogEntries returns the entries q selects, at most 1000 indexes wide
// and 4 MiB of canonical JSON (always at least one entry).
func ListLogEntries(q LogEntriesQuery) (LogEntriesPage, error) {
	size, _, err := LogTreeHead()
	if err != nil {
		return LogEntriesPage{}, err
	}
	if q.To == 0 {
		q.To = min(q.From+LogEntriesMaxRange, size)
	}
	if q.From < 0 || q.From > size {
		return LogEntriesPage{}, errLogIndexOutOfRange(q.From)
	}
	if q.To < q.From || q.To > size || q.To-q.From > LogEntriesMaxRange {
		return LogEntriesPage{}, errLogIndexOutOfRange(q.To)
	}
	page := LogEntriesPage{Entries: []LogEntryView{}, NextFrom: -1, TreeSize: size}
	if q.To == q.From {
		return page, nil
	}
	rows, err := model.ListFpLogEntries(model.FpLogEntryFilter{
		From: q.From, To: q.To, Type: q.Type, Subject: q.Subject, ModelKey: q.Model,
	}, int(q.To-q.From), 0)
	if err != nil {
		return LogEntriesPage{}, err
	}
	total := 0
	for i := range rows {
		total += len(rows[i].CanonicalJSON)
		if total > LogEntriesMaxBytes && i > 0 {
			page.NextFrom = rows[i].LogIndex
			break
		}
		page.Entries = append(page.Entries, newLogEntryView(&rows[i]))
	}
	return page, nil
}

// GetLogEntry returns the entry at index.
func GetLogEntry(index int64) (LogEntryView, error) {
	size, _, err := LogTreeHead()
	if err != nil {
		return LogEntryView{}, err
	}
	if index < 0 || index >= size {
		return LogEntryView{}, errLogIndexOutOfRange(index)
	}
	e, err := model.GetFpLogEntry(index)
	if err != nil {
		return LogEntryView{}, err
	}
	return newLogEntryView(e), nil
}

func errLogIndexOutOfRange(index int64) error {
	return common.NewMessage("Log index {{index}} is out of range", map[string]any{"index": index})
}

// LogInclusionProof proves an entry is in a tree.
type LogInclusionProof struct {
	Index    int64    `json:"index"`
	TreeSize int64    `json:"tree_size"`
	LeafHash string   `json:"leaf_hash"`
	Hashes   []string `json:"hashes"`
}

// GetInclusionProof proves entry index is in the tree of size size.
func GetInclusionProof(index, size int64) (LogInclusionProof, error) {
	proof, err := ProveInclusion(index, size)
	if err != nil {
		return LogInclusionProof{}, err
	}
	e, err := model.GetFpLogEntry(index)
	if err != nil {
		return LogInclusionProof{}, err
	}
	out := LogInclusionProof{Index: index, TreeSize: size, LeafHash: e.LeafHash, Hashes: make([]string, len(proof))}
	for i, h := range proof {
		out.Hashes[i] = hex.EncodeToString(h[:])
	}
	return out, nil
}

// LogConsistencyProof proves a tree extends an older one.
type LogConsistencyProof struct {
	OldSize int64    `json:"old_size"`
	NewSize int64    `json:"new_size"`
	Hashes  []string `json:"hashes"`
}

// GetConsistencyProof proves the tree of size newSize extends the tree of
// size oldSize.
func GetConsistencyProof(oldSize, newSize int64) (LogConsistencyProof, error) {
	proof, err := ProveConsistency(oldSize, newSize)
	if err != nil {
		return LogConsistencyProof{}, err
	}
	out := LogConsistencyProof{OldSize: oldSize, NewSize: newSize, Hashes: make([]string, len(proof))}
	for i, h := range proof {
		out.Hashes[i] = hex.EncodeToString(h[:])
	}
	return out, nil
}

// LogAnchorView is an anchor without its request body, error or attempts.
type LogAnchorView struct {
	Id             int64           `json:"id"`
	Kind           string          `json:"kind"`
	Target         string          `json:"target"`
	CheckpointSize int64           `json:"checkpoint_size"`
	Digest         string          `json:"digest"`
	Status         string          `json:"status"`
	CreatedAt      int64           `json:"created_at"`
	ConfirmedAt    int64           `json:"confirmed_at"`
	Receipt        json.RawMessage `json:"receipt"`
}

// ListLogAnchors returns the anchors of checkpoints from fromSize on, or of
// the checkpoint checkpointSize when it is > 0, at most limit (1..200,
// default 200). A receipt that is not JSON is returned as a JSON string.
func ListLogAnchors(fromSize, checkpointSize int64, limit int) ([]LogAnchorView, error) {
	if limit <= 0 || limit > LogListMaxLimit {
		limit = LogListMaxLimit
	}
	rows, err := model.ListFpAnchors(fromSize, checkpointSize, limit)
	if err != nil {
		return nil, err
	}
	views := make([]LogAnchorView, len(rows))
	for i, a := range rows {
		receipt := json.RawMessage("null")
		if a.Receipt != "" {
			var decoded any
			if common.UnmarshalJsonStr(string(a.Receipt), &decoded) == nil {
				receipt = json.RawMessage(a.Receipt)
			} else if receipt, err = common.Marshal(string(a.Receipt)); err != nil {
				return nil, err
			}
		}
		views[i] = LogAnchorView{
			Id: a.Id, Kind: a.Kind, Target: a.Target, CheckpointSize: a.CheckpointSize, Digest: a.Digest,
			Status: a.Status, CreatedAt: a.CreatedAt, ConfirmedAt: a.ConfirmedAt, Receipt: receipt,
		}
	}
	return views, nil
}

// LogPubKeys are the log's public keys, each with the range of log indexes
// over which a keys entry listed it: from the keys entry that added it to
// the one that dropped it (-1 while it is listed).
type LogPubKeys struct {
	Origin       string           `json:"origin"`
	EntrySchema  string           `json:"entry_schema"`
	LogKeys      []LogKeyRange    `json:"log_keys"`
	AnchorKeys   []AnchorKeyRange `json:"anchor_keys"`
	Rekor        *RekorTarget     `json:"rekor"`
	OTSCalendars []string         `json:"ots_calendars"`
	LabelScheme  string           `json:"label_scheme"`
}

// LogKeyRange is a log verifier key and when it was listed.
type LogKeyRange struct {
	VKey         string `json:"vkey"`
	FromLogIndex int64  `json:"from_log_index"`
	ToLogIndex   int64  `json:"to_log_index"`
}

// AnchorKeyRange is an anchor public key and when it was listed.
type AnchorKeyRange struct {
	KeyID        string `json:"key_id"`
	PublicKeyPEM string `json:"public_key_pem"`
	FromLogIndex int64  `json:"from_log_index"`
	ToLogIndex   int64  `json:"to_log_index"`
}

// GetLogPubKeys derives the public keys from the keys entries.
func GetLogPubKeys() (LogPubKeys, error) {
	state, err := model.GetFpLogState(model.DB)
	if err != nil {
		return LogPubKeys{}, err
	}
	if state == nil {
		return LogPubKeys{}, ErrLogNotInitialized
	}
	entries, err := model.ListFpLogEntries(model.FpLogEntryFilter{Type: string(LogEntryKeys)}, 0, 0)
	if err != nil {
		return LogPubKeys{}, err
	}
	out := LogPubKeys{Origin: state.Origin, EntrySchema: LogEntrySchemaV1, LogKeys: []LogKeyRange{}, AnchorKeys: []AnchorKeyRange{}, OTSCalendars: []string{}}
	openLog := map[string]int{}    // vkey -> position in out.LogKeys
	openAnchor := map[string]int{} // key id -> position in out.AnchorKeys
	for _, e := range entries {
		var envelope struct {
			Body LogKeysBody `json:"body"`
		}
		if err := common.UnmarshalJsonStr(string(e.CanonicalJSON), &envelope); err != nil {
			return LogPubKeys{}, err
		}
		body := envelope.Body
		for _, vkey := range body.LogVerifierKeys {
			if _, ok := openLog[vkey]; !ok {
				openLog[vkey] = len(out.LogKeys)
				out.LogKeys = append(out.LogKeys, LogKeyRange{VKey: vkey, FromLogIndex: e.LogIndex, ToLogIndex: -1})
			}
		}
		for vkey, i := range openLog {
			if !slices.Contains(body.LogVerifierKeys, vkey) {
				out.LogKeys[i].ToLogIndex = e.LogIndex
				delete(openLog, vkey)
			}
		}
		listed := make([]string, len(body.AnchorKeys))
		for k, key := range body.AnchorKeys {
			listed[k] = key.KeyID
			if _, ok := openAnchor[key.KeyID]; ok {
				continue
			}
			der, err := base64.StdEncoding.DecodeString(key.PublicKeyDER)
			if err != nil {
				return LogPubKeys{}, err
			}
			openAnchor[key.KeyID] = len(out.AnchorKeys)
			out.AnchorKeys = append(out.AnchorKeys, AnchorKeyRange{
				KeyID:        key.KeyID,
				PublicKeyPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
				FromLogIndex: e.LogIndex,
				ToLogIndex:   -1,
			})
		}
		for id, i := range openAnchor {
			if !slices.Contains(listed, id) {
				out.AnchorKeys[i].ToLogIndex = e.LogIndex
				delete(openAnchor, id)
			}
		}
		if body.Rekor != nil {
			out.Rekor = body.Rekor
		}
		if body.OTSCalendars != nil {
			out.OTSCalendars = body.OTSCalendars
		}
		out.LabelScheme = cmp.Or(body.LabelScheme, out.LabelScheme)
	}
	return out, nil
}

// LogStatus is the admin view of the log and its keys; it holds public keys
// and ids only.
type LogStatus struct {
	Initialized        bool                       `json:"initialized"`
	Origin             string                     `json:"origin"`
	TreeSize           int64                      `json:"tree_size"`
	RootHash           string                     `json:"root_hash"`
	CheckpointSize     int64                      `json:"checkpoint_size"`
	CheckpointAt       int64                      `json:"checkpoint_at"`
	Signer             LogKeyStatus               `json:"signer"`
	PreviousSigner     LogKeyStatus               `json:"previous_signer"`
	AnchorKey          LogKeyStatus               `json:"anchor_key"`
	LabelKeyReadable   bool                       `json:"label_key_readable"`
	ConfigurationError map[string]*common.Message `json:"configuration_errors"`
	// Anchors are the anchors by kind and status, each group with its
	// newest anchor; Notices the recent root notices about the log and its
	// anchors.
	Anchors []LogAnchorGroup `json:"anchors"`
	Notices []LogNoticeView  `json:"notices"`
}

// LogAnchorGroup is the anchors of one kind in one status: how many there
// are and the newest of them.
type LogAnchorGroup struct {
	Kind   string             `json:"kind"`
	Status string             `json:"status"`
	Count  int64              `json:"count"`
	Latest LogAnchorStatusRow `json:"latest"`
}

// LogAnchorStatusRow is an anchor as the status view shows it: where it
// stands, its retries, its last failure class and when root was told about
// it (alerted_at, 0 for never).
type LogAnchorStatusRow struct {
	Id             int64  `json:"id"`
	CheckpointSize int64  `json:"checkpoint_size"`
	Target         string `json:"target"`
	CreatedAt      int64  `json:"created_at"`
	ConfirmedAt    int64  `json:"confirmed_at"`
	Attempts       int    `json:"attempts"`
	NextAttemptAt  int64  `json:"next_attempt_at"`
	LastError      string `json:"last_error"`
	AlertedAt      int64  `json:"alerted_at"`
}

// LogNoticeView is a root notice about the log or its anchors as last sent:
// its kind, subject, time, count and params.
type LogNoticeView struct {
	Kind       string `json:"kind"`
	Subject    string `json:"subject"`
	LastSentAt int64  `json:"last_sent_at"`
	SentCount  int64  `json:"sent_count"`
	LastDetail string `json:"last_detail"`
}

// logNoticeKinds are the root notices about the log and its anchors;
// logStatusNotices is how many of them the status view shows.
var logNoticeKinds = []string{
	NoticeLogSelfCheckFailed, NoticeLogKeyProblem, NoticeAnchorOverdue, NoticeOTSCalendarsShort,
	NoticeOTSUnconfirmed, NoticeRekorFailed, NoticeAnchorKeyMissing,
}

const logStatusNotices = 20

// LogKeyStatus is a configured key: its public form and whether the newest
// keys entry lists it.
type LogKeyStatus struct {
	Configured bool   `json:"configured"`
	Key        string `json:"key"`
	Listed     bool   `json:"listed"`
}

// GetLogStatus reports the log, its newest checkpoint and the configured
// keys. Key problems are reported as translatable messages under the name
// of the key, never with key text or file paths; any other error fails the
// call.
func GetLogStatus() (LogStatus, error) {
	status := LogStatus{ConfigurationError: map[string]*common.Message{}, Anchors: []LogAnchorGroup{}, Notices: []LogNoticeView{}}
	reportProblem := func(name string, err error) error {
		var message *common.Message
		if !errors.As(err, &message) {
			return err
		}
		status.ConfigurationError[name] = message
		return nil
	}
	state, err := model.GetFpLogState(model.DB)
	if err != nil {
		return status, err
	}
	var keys LogKeysBody
	if state != nil {
		status.Initialized, status.Origin, status.TreeSize, status.RootHash = true, state.Origin, state.TreeSize, state.RootHash
		if _, keys, err = latestLogKeys(model.DB, 0); err != nil {
			return status, err
		}
		latest, err := model.GetLatestFpCheckpoint()
		if err != nil {
			return status, err
		}
		if latest != nil {
			status.CheckpointSize, status.CheckpointAt = latest.TreeSize, latest.CreatedAt
		}
		if _, err := ChannelLabel(model.DB, 0); err != nil {
			if err := reportProblem("label_key", err); err != nil {
				return status, err
			}
		} else {
			status.LabelKeyReadable = true
		}
	}
	signers := []struct {
		name     string
		previous bool
		status   *LogKeyStatus
	}{{"signer", false, &status.Signer}, {"previous_signer", true, &status.PreviousSigner}}
	for _, s := range signers {
		signer, err := LoadLogSigner(s.previous)
		if err != nil {
			if err := reportProblem(s.name, err); err != nil {
				return status, err
			}
			continue
		}
		if signer == nil {
			continue
		}
		*s.status = LogKeyStatus{Configured: true, Key: signer.VKey, Listed: slices.Contains(keys.LogVerifierKeys, signer.VKey)}
		if state != nil && signer.Origin != state.Origin {
			status.ConfigurationError[s.name] = errLogOriginMismatch(signer.Origin, state.Origin)
		}
	}
	anchor, err := LoadAnchorSigner()
	switch {
	case err != nil:
		if err := reportProblem("anchor_key", err); err != nil {
			return status, err
		}
	case anchor != nil:
		status.AnchorKey = LogKeyStatus{Configured: true, Key: anchor.KeyID,
			Listed: slices.ContainsFunc(keys.AnchorKeys, func(k AnchorKey) bool { return k.KeyID == anchor.KeyID })}
	}
	groups, err := model.SummarizeFpAnchors()
	if err != nil {
		return status, err
	}
	for _, g := range groups {
		a := g.Latest
		status.Anchors = append(status.Anchors, LogAnchorGroup{Kind: g.Kind, Status: g.Status, Count: g.Count, Latest: LogAnchorStatusRow{
			Id: a.Id, CheckpointSize: a.CheckpointSize, Target: a.Target, CreatedAt: a.CreatedAt, ConfirmedAt: a.ConfirmedAt,
			Attempts: a.Attempts, NextAttemptAt: a.NextAttemptAt, LastError: a.LastError, AlertedAt: a.AlertedAt,
		}})
	}
	notices, err := model.ListFpAdminNoticesByKind(logNoticeKinds, logStatusNotices)
	if err != nil {
		return status, err
	}
	for _, n := range notices {
		status.Notices = append(status.Notices, LogNoticeView{
			Kind: n.Kind, Subject: n.Subject, LastSentAt: n.LastSentAt, SentCount: n.SentCount, LastDetail: n.LastDetail,
		})
	}
	return status, nil
}

// AppendAnnotation appends an annotation about entry target, after
// ValidatePublicNote.
func AppendAnnotation(ctx context.Context, target int64, note string) (AppendedEntry, error) {
	if err := ValidatePublicNote(note); err != nil {
		return AppendedEntry{}, err
	}
	entry, _, err := AppendForSubject(ctx, nil, func(tx *gorm.DB) (LogAppend, error) {
		state, err := model.GetFpLogState(tx)
		if err != nil {
			return LogAppend{}, err
		}
		if state == nil {
			return LogAppend{}, ErrLogNotInitialized
		}
		if target < 0 || target >= state.TreeSize {
			return LogAppend{}, common.NewMessage("Annotation target {{index}} does not exist", map[string]any{"index": target})
		}
		return LogAppend{
			Type:    LogEntryAnnotation,
			Body:    AnnotationBody{TargetLogIndex: target, Note: note, At: CurrentDeps().Now().Unix()},
			Subject: "entry:" + strconv.FormatInt(target, 10),
		}, nil
	}, nil)
	return entry, err
}
