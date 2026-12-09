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
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"golang.org/x/mod/sumdb/tlog"
	"gorm.io/gorm"
)

// The transparency log (spec §12) is an RFC 6962 Merkle tree of entries,
// each the RFC 8785 canonical JSON of a LogEnvelope. Its tree hashes live in
// fp_log_hashes keyed by the tlog storage index, its entries in
// fp_log_entries, and the single row of fp_log_state orders the appends.

// LogEntrySchemaV1 is the schema of every entry envelope.
const LogEntrySchemaV1 = "fp-log/v1"

// MaxLogEntryBytes bounds one entry's canonical JSON, so that one INSERT
// stays within MySQL 5.7's default 4 MiB max_allowed_packet.
const MaxLogEntryBytes = 1 << 20

const (
	// logIndexColumnMaxBytes is the size of the model_key and subject
	// columns of fp_log_entries.
	logIndexColumnMaxBytes = 128
	// An append that lost a race is retried this often, after
	// logAppendBackoff·2^k plus up to 50% jitter.
	logAppendMaxAttempts = 5
	logAppendBackoff     = 50 * time.Millisecond
	// logInitializedTTL is how long LogInitialized trusts an earlier "yes".
	logInitializedTTL = 60 * time.Second
)

var (
	ErrLogNotInitialized = common.NewMessage("The transparency log is not initialized")
	ErrLogEntryTooLarge  = common.NewMessage("Transparency log entry is too large")
	// ErrLogSubjectExists refuses a LogAppend with UniqueSubject whose
	// subject already has an entry.
	ErrLogSubjectExists = errors.New("fingerprint: the log already has an entry with this subject")
)

// LogAppend is one entry to append.
type LogAppend struct {
	Type LogEntryType
	// Body is one of the *Body structs of log_entries.go.
	Body any
	// ModelKey and Subject are index columns of at most 128 bytes; ModelKey
	// is "" when the entry is about no model.
	ModelKey string
	Subject  string
	// UniqueSubject refuses the append with ErrLogSubjectExists when an
	// entry with Subject already exists. The check runs under the
	// fp_log_state lock, so it is race-free across nodes. It is for entries
	// with no subject row to lock (anchors, evaluation imports).
	UniqueSubject bool
}

// AppendedEntry is where an append landed.
type AppendedEntry struct {
	Index    int64
	LeafHash tlog.Hash
	TreeSize int64     // Index+1
	Root     tlog.Hash // root after this entry
	Time     int64     // envelope time
}

// AppendLogEntryTx appends a in the caller's transaction. It must be the
// last lock the transaction takes: it locks fp_log_state, and afterwards the
// transaction may only write rows it already holds or insert new rows.
// Every statement of the transaction must use tx (SQLite has one writer).
// It never retries; a lost race returns an error model.IsFpLogRetryable
// accepts, and the caller retries the whole transaction (AppendForSubject).
func AppendLogEntryTx(tx *gorm.DB, a LogAppend) (AppendedEntry, error) {
	if !slices.Contains(appendableLogEntryTypes, a.Type) {
		return AppendedEntry{}, fmt.Errorf("fingerprint: log entries of type %q cannot be appended", a.Type)
	}
	if body := reflect.ValueOf(a.Body); !body.IsValid() || body.Kind() == reflect.Pointer && body.IsNil() {
		return AppendedEntry{}, errors.New("fingerprint: a log entry needs a body")
	}
	if a.Subject == "" {
		return AppendedEntry{}, errors.New("fingerprint: a log entry needs a subject")
	}
	for _, value := range []string{a.ModelKey, a.Subject} {
		if len(value) > logIndexColumnMaxBytes || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return AppendedEntry{}, fmt.Errorf("fingerprint: log index value %q must be valid UTF-8 of at most %d bytes without NUL", value, logIndexColumnMaxBytes)
		}
	}
	state, err := model.LockFpLogState(tx)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return AppendedEntry{}, ErrLogNotInitialized
	}
	if err != nil {
		return AppendedEntry{}, err
	}
	if a.UniqueSubject {
		exists, err := model.HasFpLogEntryWithSubject(tx, a.Subject)
		if err != nil {
			return AppendedEntry{}, err
		}
		if exists {
			return AppendedEntry{}, ErrLogSubjectExists
		}
	}
	n := state.TreeSize
	// Entry times never go backwards, even across masters with skewed clocks.
	t := max(CurrentDeps().Now().Unix(), state.LastEntryTime)
	canonical, err := CanonicalJSON(LogEnvelope{Schema: LogEntrySchemaV1, Type: a.Type, Time: t, Body: a.Body})
	if err != nil {
		return AppendedEntry{}, err
	}
	if len(canonical) > MaxLogEntryBytes {
		return AppendedEntry{}, ErrLogEntryTooLarge
	}
	leaf := tlog.RecordHash(canonical)
	// Locking reads are current reads: under MySQL's repeatable read a
	// snapshot taken before the log lock would miss hashes committed since.
	reader := logHashReader{db: tx, locking: true}
	hashes, err := tlog.StoredHashesForRecordHash(n, leaf, reader)
	if err != nil {
		return AppendedEntry{}, err
	}
	base := tlog.StoredHashIndex(0, n)
	rows := make([]model.FpLogHash, len(hashes))
	reader.written = make(map[int64]tlog.Hash, len(hashes))
	for i, h := range hashes {
		rows[i] = model.FpLogHash{StorageIndex: base + int64(i), Hash: hex.EncodeToString(h[:])}
		reader.written[base+int64(i)] = h
	}
	if err := model.InsertFpLogHashes(tx, rows); err != nil {
		return AppendedEntry{}, err
	}
	// The new hashes come from memory, not from rows read back in tx.
	root, err := tlog.TreeHash(n+1, reader)
	if err != nil {
		return AppendedEntry{}, err
	}
	if err := model.InsertFpLogEntry(tx, &model.FpLogEntry{
		LogIndex:      n,
		Type:          string(a.Type),
		CanonicalJSON: model.LongText(canonical),
		LeafHash:      hex.EncodeToString(leaf[:]),
		CreatedAt:     t,
		ModelKey:      a.ModelKey,
		Subject:       a.Subject,
	}); err != nil {
		return AppendedEntry{}, err
	}
	if err := model.AdvanceFpLogState(tx, n, n+1, hex.EncodeToString(root[:]), t); err != nil {
		return AppendedEntry{}, err
	}
	return AppendedEntry{Index: n, LeafHash: leaf, TreeSize: n + 1, Root: root, Time: t}, nil
}

// AppendForSubject appends exactly one entry about a row, in one
// transaction: lock locks the subject row and reports whether it is already
// logged (then nothing is appended and its stored index is returned with
// false); build makes the entry; writeBack stores the index on the subject
// row. lock and writeBack may be nil. The whole transaction is retried up to
// 5 times on model.IsFpLogRetryable errors, honouring ctx between attempts.
func AppendForSubject(ctx context.Context,
	lock func(tx *gorm.DB) (logged bool, index int64, err error),
	build func(tx *gorm.DB) (LogAppend, error),
	writeBack func(tx *gorm.DB, e AppendedEntry) error) (AppendedEntry, bool, error) {
	var entry AppendedEntry
	var appended bool
	err := retryLogTx(ctx, func(tx *gorm.DB) error {
		entry, appended = AppendedEntry{}, false
		if lock != nil {
			logged, index, err := lock(tx)
			if err != nil {
				return err
			}
			if logged {
				entry.Index = index
				return nil
			}
		}
		a, err := build(tx)
		if err != nil {
			return err
		}
		e, err := AppendLogEntryTx(tx, a)
		if err != nil {
			return err
		}
		if writeBack != nil {
			if err := writeBack(tx, e); err != nil {
				return err
			}
		}
		entry, appended = e, true
		return nil
	})
	return entry, appended, err
}

// retryLogTx runs fn in a transaction, again after a lost append race
// (model.IsFpLogRetryable), at most logAppendMaxAttempts times.
func retryLogTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return retryLogAppend(ctx, func() error {
		return model.DB.WithContext(ctx).Transaction(fn)
	})
}

// retryLogAppend runs fn, which runs a transaction that appends to the log,
// again after it lost an append race (model.IsFpLogRetryable), at most
// logAppendMaxAttempts times, waiting waitLogRetry between attempts.
func retryLogAppend(ctx context.Context, fn func() error) error {
	for attempt := range logAppendMaxAttempts {
		err := fn()
		if err == nil || !model.IsFpLogRetryable(err) || attempt == logAppendMaxAttempts-1 {
			return err
		}
		if err := waitLogRetry(ctx, attempt); err != nil {
			return err
		}
	}
	return nil
}

// waitLogRetry waits before retrying a transaction whose attempt (counted
// from 0) lost an append race: logAppendBackoff·2^attempt plus up to 50%
// jitter. It returns ctx's error when ctx ends first.
func waitLogRetry(ctx context.Context, attempt int) error {
	delay := logAppendBackoff << attempt
	delay += time.Duration(rand.Int64N(int64(delay)/2 + 1))
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// logInitializedUntil caches a positive LogInitialized answer per database.
type logInitializedUntil struct {
	db    *gorm.DB
	until time.Time
}

var logInitializedCache atomic.Pointer[logInitializedUntil]

// LogInitialized reports whether the log exists (its fp_log_state row). A
// "yes" is cached for 60 s, since a log is never removed; a "no" is asked
// again every time. It reads model.DB: never call it inside a transaction.
func LogInitialized() (bool, error) {
	now := time.Now()
	if cached := logInitializedCache.Load(); cached != nil && cached.db == model.DB && now.Before(cached.until) {
		return true, nil
	}
	state, err := model.GetFpLogState(model.DB)
	if err != nil || state == nil {
		return false, err
	}
	logInitializedCache.Store(&logInitializedUntil{db: model.DB, until: now.Add(logInitializedTTL)})
	return true, nil
}

// logTaskCacheKey is the cachedTaskAnswer key of LogTaskEnabled.
const logTaskCacheKey = "log"

// LogTaskEnabled is Enabled() of the log's system tasks (checkpoint,
// anchor, batch lifecycle): whether the log exists, cached for 60 s either
// way because the scheduler asks every 15 s (dt §6.3). InitLog drops the
// cached answer; a failed query is logged and answers false until the
// minute has passed.
func LogTaskEnabled() bool {
	return cachedTaskAnswer(logTaskCacheKey, int64(logInitializedTTL/time.Second), CurrentDeps().Now().Unix(), LogInitialized)
}

// LogTreeHead returns the committed size and root of the log.
func LogTreeHead() (int64, tlog.Hash, error) {
	state, err := model.GetFpLogState(model.DB)
	if err != nil {
		return 0, tlog.Hash{}, err
	}
	if state == nil {
		return 0, tlog.Hash{}, ErrLogNotInitialized
	}
	if state.TreeSize == 0 {
		return 0, tlog.Hash{}, nil
	}
	root, err := parseLogHash(state.RootHash)
	return state.TreeSize, root, err
}

// LogHashReader reads stored tree hashes with db, without locks, in request
// order; a missing hash is an error.
func LogHashReader(db *gorm.DB) tlog.HashReader {
	return logHashReader{db: db}
}

// ProveInclusion proves that entry index is in the tree of size size, for
// 0 <= index < size <= the committed size.
func ProveInclusion(index, size int64) (tlog.RecordProof, error) {
	committed, _, err := LogTreeHead()
	if err != nil {
		return nil, err
	}
	if size < 1 || size > committed {
		return nil, errTreeSizeOutOfRange(size)
	}
	if index < 0 || index >= size {
		return nil, common.NewMessage("Log index {{index}} is out of range", map[string]any{"index": index})
	}
	return tlog.ProveRecord(size, index, LogHashReader(model.DB))
}

// ProveConsistency proves that the tree of size oldSize is a prefix of the
// tree of size newSize, for 1 <= oldSize <= newSize <= the committed size.
func ProveConsistency(oldSize, newSize int64) (tlog.TreeProof, error) {
	committed, _, err := LogTreeHead()
	if err != nil {
		return nil, err
	}
	if newSize < 1 || newSize > committed {
		return nil, errTreeSizeOutOfRange(newSize)
	}
	if oldSize < 1 || oldSize > newSize {
		return nil, errTreeSizeOutOfRange(oldSize)
	}
	return tlog.ProveTree(newSize, oldSize, LogHashReader(model.DB))
}

func errTreeSizeOutOfRange(size int64) error {
	return common.NewMessage("Tree size {{size}} is out of range", map[string]any{"size": size})
}

// logHashReader reads fp_log_hashes with db, with locking reads when locking
// is set; written holds hashes of the current append that are not read back.
type logHashReader struct {
	db      *gorm.DB
	locking bool
	written map[int64]tlog.Hash
}

func (r logHashReader) ReadHashes(indexes []int64) ([]tlog.Hash, error) {
	missing := make([]int64, 0, len(indexes))
	for _, index := range indexes {
		if _, ok := r.written[index]; !ok {
			missing = append(missing, index)
		}
	}
	stored, err := model.ReadFpLogHashes(r.db, missing, r.locking)
	if err != nil {
		return nil, err
	}
	hashes := make([]tlog.Hash, len(indexes))
	for i, index := range indexes {
		if h, ok := r.written[index]; ok {
			hashes[i] = h
			continue
		}
		text, ok := stored[index]
		if !ok {
			return nil, fmt.Errorf("fingerprint: log hash %d is missing", index)
		}
		if hashes[i], err = parseLogHash(text); err != nil {
			return nil, fmt.Errorf("fingerprint: log hash %d: %w", index, err)
		}
	}
	return hashes, nil
}

// parseLogHash parses a stored hex SHA-256 tree hash.
func parseLogHash(text string) (tlog.Hash, error) {
	var h tlog.Hash
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw) != len(h) {
		return h, errors.New("fingerprint: malformed log hash")
	}
	copy(h[:], raw)
	return h, nil
}
