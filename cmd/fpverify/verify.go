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

// verify.go runs the steps the commands share (the trust walk and the
// consistency with the saved checkpoint) and the rest of verify-log and
// verify-entry: anchors, the full scan and single entries.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/sumdb/tlog"
)

// maxReportedProblems bounds the problems one scan reports.
const maxReportedProblems = 20

// otsUnconfirmedAfter is how long an OpenTimestamps proof may stay
// unconfirmed before --require-ots fails it.
const otsUnconfirmedAfter = 48 * time.Hour

// Bounds of the anchor coverage check: the UTC days one run checks, and the
// missing days it lists by date.
const (
	maxCoverageDays    = 3660
	maxListedDaysShown = 31
)

// usageError is a command line that cannot run (exit 2).
type usageError struct {
	msg string
}

func (e *usageError) Error() string { return e.msg }

// verifier is one run of a command against a log.
type verifier struct {
	deps      deps
	f         *fetcher
	rep       *report
	statePath string
	pinned    []string

	origin string
	cp     checkpoint
	state  *trustState
	// saved is the checkpoint the state held before this run.
	saved *savedCheckpoint
	// keysSeen are the keys entries the walk applied.
	keysSeen []int64

	proved  map[string]bool
	entries map[int64]*logEntry
}

func newVerifier(d deps, f *fetcher, rep *report, statePath string, pinned []string) *verifier {
	return &verifier{deps: d, f: f, rep: rep, statePath: statePath, pinned: pinned, proved: map[string]bool{}, entries: map[int64]*logEntry{}}
}

// establish runs steps 1–3 of verify-log: the latest checkpoint, the trust
// walk to the keys that sign it, and its consistency with the saved
// checkpoint. It reports false when the run cannot go on.
func (v *verifier) establish(ctx context.Context) (bool, error) {
	var view checkpointView
	if err := v.f.api(ctx, "/checkpoint", nil, &view); err != nil {
		v.rep.record("latest checkpoint", err)
		return false, nil
	}
	cp, err := parseCheckpoint(view)
	if err != nil {
		v.rep.fail("latest checkpoint", "%s", err.Error())
		return false, nil
	}
	v.cp, v.origin = cp, cp.Origin
	v.rep.Origin, v.rep.TreeSize, v.rep.RootHash = cp.Origin, cp.Size, cp.rootHex()
	for _, vkey := range v.pinned {
		name, err := vkeyName(vkey)
		if err != nil {
			return false, &usageError{msg: err.Error()}
		}
		if name != cp.Origin {
			v.rep.fail("log origin", "the pinned key names %s, but the log's origin is %s", name, cp.Origin)
			return false, nil
		}
	}

	if v.statePath == "" {
		if v.statePath, err = defaultStatePath(v.deps.getenv, cp.Origin); err != nil {
			return false, &usageError{msg: err.Error()}
		}
	}
	st, err := loadTrustState(v.statePath)
	if err != nil {
		return false, &usageError{msg: err.Error()}
	}
	switch {
	case st == nil && len(v.pinned) == 0:
		return false, &usageError{msg: fmt.Sprintf("no trust state for %s at %s: pin the log key with --vkey (from the operator, never from /pubkeys)", cp.Origin, v.statePath)}
	case st == nil:
		st = &trustState{Origin: cp.Origin}
		st.pinKeys(v.pinned)
		v.rep.info("trust", "first run: pinned %s", strings.Join(v.pinned, ", "))
	case st.Origin != cp.Origin:
		v.rep.fail("log origin", "the trust state %s is for %s, but the log's origin is %s", v.statePath, st.Origin, cp.Origin)
		return false, nil
	default:
		if len(v.pinned) > 0 {
			st.pinKeys(v.pinned)
			v.rep.info("trust", "re-pinned %s", strings.Join(v.pinned, ", "))
		}
	}
	v.state = st
	if st.Checkpoint != nil {
		saved := *st.Checkpoint
		v.saved = &saved
	}

	if err := v.walkKeys(ctx); err != nil {
		v.rep.record("log keys", err)
		return false, nil
	}
	if !v.checkSaved(ctx) {
		return false, nil
	}
	return true, nil
}

// checkSaved is step 3: the latest checkpoint against the saved one.
func (v *verifier) checkSaved(ctx context.Context) bool {
	saved := v.saved
	if saved == nil {
		v.rep.ok("consistency", "no saved checkpoint; the tree of size %d is now trusted", v.cp.Size)
		return true
	}
	savedRoot, err := parseHash(saved.Root)
	if err != nil {
		v.rep.fail("consistency", "the saved checkpoint root is malformed")
		return false
	}
	switch {
	case v.cp.Size < saved.Size:
		v.rep.fail("consistency", "rollback: the latest checkpoint has size %d, smaller than the saved size %d", v.cp.Size, saved.Size)
		return false
	case v.cp.Size == saved.Size && v.cp.Root != savedRoot:
		evidence := v.writeForkEvidence(saved.Note, v.cp.Note)
		v.rep.fail("consistency", "fork: two signed checkpoints of size %d state different roots; %s", saved.Size, evidence)
		return false
	case v.cp.Size == saved.Size:
		v.rep.ok("consistency", "the tree of size %d is unchanged", saved.Size)
		return true
	}
	if err := v.consistent(ctx, saved.Size, savedRoot, v.cp.Size, v.cp.Root); err != nil {
		v.rep.record("consistency", err)
		return false
	}
	v.rep.ok("consistency", "the tree of size %d extends the saved tree of size %d", v.cp.Size, saved.Size)
	return true
}

// writeForkEvidence writes both signed notes next to the state file and
// says where.
func (v *verifier) writeForkEvidence(savedNote, latestNote string) string {
	path := filepath.Join(filepath.Dir(v.statePath), fmt.Sprintf("fpverify-fork-%d.txt", v.deps.now().Unix()))
	text := "Two checkpoints of the same tree size with different roots, both signed by keys trusted at that size.\n\n" +
		"Saved checkpoint:\n" + savedNote + "\nLatest checkpoint:\n" + latestNote
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "the evidence could not be written: " + err.Error()
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return "the evidence could not be written: " + err.Error()
	}
	return "both signed notes were written to " + path
}

// consistent proves the tree (newSize, newRoot) extends (oldSize, oldRoot).
func (v *verifier) consistent(ctx context.Context, oldSize int64, oldRoot tlog.Hash, newSize int64, newRoot tlog.Hash) error {
	key := fmt.Sprintf("c/%d/%x/%d/%x", oldSize, oldRoot, newSize, newRoot)
	if v.proved[key] {
		return nil
	}
	switch {
	case oldSize == newSize && oldRoot == newRoot:
		return nil
	case oldSize >= newSize:
		return fmt.Errorf("the tree of size %d cannot extend the tree of size %d with another root", newSize, oldSize)
	}
	var proof consistencyProofView
	if err := v.f.api(ctx, "/proof/consistency", queryOf("old", itoa(oldSize), "new", itoa(newSize)), &proof); err != nil {
		return err
	}
	if err := checkConsistency(proof, oldSize, oldRoot, newSize, newRoot); err != nil {
		return err
	}
	v.proved[key] = true
	return nil
}

// proveIncluded proves e is in the latest checkpoint's tree.
func (v *verifier) proveIncluded(ctx context.Context, e *logEntry) error {
	return v.proveIncludedIn(ctx, e, v.cp)
}

// proveIncludedIn proves e is in the tree of checkpoint c.
func (v *verifier) proveIncludedIn(ctx context.Context, e *logEntry, c checkpoint) error {
	key := fmt.Sprintf("i/%d/%x/%d/%x", e.Index, e.Leaf, c.Size, c.Root)
	if v.proved[key] {
		return nil
	}
	if e.Index >= c.Size {
		return incompletef("entry %d is not in the tree of size %d", e.Index, c.Size)
	}
	var proof inclusionProofView
	if err := v.f.api(ctx, "/proof/inclusion", queryOf("index", itoa(e.Index), "size", itoa(c.Size)), &proof); err != nil {
		return err
	}
	if err := checkInclusion(proof, e.Index, c.Size, c.Root, e.Leaf); err != nil {
		return err
	}
	v.proved[key] = true
	return nil
}

// listViews calls fn with every served entry in [from, to) of typ and
// subject ("" for any), page by page.
func (v *verifier) listViews(ctx context.Context, from, to int64, typ, subject string, fn func(entryView) error) error {
	for from < to {
		end := min(from+1000, to)
		var page entriesPage
		if err := v.f.api(ctx, "/entries", queryOf("from", itoa(from), "to", itoa(end), "type", typ, "subject", subject), &page); err != nil {
			return err
		}
		last := from - 1
		for _, view := range page.Entries {
			if view.Index <= last || view.Index >= end {
				return incompletef("the entries page [%d, %d) holds entry %d out of order", from, end, view.Index)
			}
			if typ != "" && view.Type != typ {
				return fmt.Errorf("a listing of %s entries returned entry %d of type %s", typ, view.Index, view.Type)
			}
			last = view.Index
			if err := fn(view); err != nil {
				return err
			}
		}
		switch {
		case page.NextFrom < 0:
			from = end
		case page.NextFrom <= max(last, from) || page.NextFrom > end:
			return incompletef("the entries page [%d, %d) continues at %d", from, end, page.NextFrom)
		default:
			from = page.NextFrom
		}
	}
	return nil
}

// listEntries is listViews with each entry checked by parseEntry.
func (v *verifier) listEntries(ctx context.Context, from, to int64, typ, subject string, fn func(*logEntry) error) error {
	return v.listViews(ctx, from, to, typ, subject, func(view entryView) error {
		e, err := parseEntry(view)
		if err != nil {
			return err
		}
		return fn(e)
	})
}

// fetchEntry returns entry index, checked and included in the verified
// tree.
func (v *verifier) fetchEntry(ctx context.Context, index int64) (*logEntry, error) {
	if e, ok := v.entries[index]; ok {
		return e, nil
	}
	if index < 0 || index >= v.cp.Size {
		return nil, incompletef("entry %d is not covered by the latest checkpoint (size %d)", index, v.cp.Size)
	}
	var view entryView
	if err := v.f.api(ctx, "/entries/"+itoa(index), nil, &view); err != nil {
		return nil, err
	}
	if view.Index != index {
		return nil, fmt.Errorf("the server returned entry %d for entry %d", view.Index, index)
	}
	e, err := parseEntry(view)
	if err != nil {
		return nil, err
	}
	if err := v.proveIncluded(ctx, e); err != nil {
		return nil, err
	}
	v.entries[index] = e
	return e, nil
}

// saveState writes the trust state after a fully verified run.
func (v *verifier) saveState() {
	if v.state == nil || v.rep.ExitCode != exitVerified {
		return
	}
	v.state.Checkpoint = &savedCheckpoint{Size: v.cp.Size, Root: v.cp.rootHex(), Note: v.cp.Note}
	if err := saveTrustState(v.statePath, v.state); err != nil {
		v.rep.record("trust state", incompletef("write %s: %s", v.statePath, err.Error()))
		v.rep.finish()
		return
	}
	v.rep.info("trust state", "saved to %s", v.statePath)
}

// ---------------------------------------------------------------------------
// Anchors (verify-log step 4)
// ---------------------------------------------------------------------------

// anchorView is an anchor as the log lists it.
type anchorView struct {
	ID             int64   `json:"id"`
	Kind           string  `json:"kind"`
	Target         string  `json:"target"`
	CheckpointSize int64   `json:"checkpoint_size"`
	Digest         string  `json:"digest"`
	Status         string  `json:"status"`
	CreatedAt      int64   `json:"created_at"`
	ConfirmedAt    int64   `json:"confirmed_at"`
	Receipt        rawJSON `json:"receipt"`
}

// Anchor kinds and statuses.
const (
	anchorKindRekor = "rekor"
	anchorKindOTS   = "ots"
	anchorConfirmed = "confirmed"
	anchorPending   = "pending"
	anchorFailed    = "failed"
)

// anchorOptions are the anchor flags of verify-log.
type anchorOptions struct {
	mode           string
	requireAnchors bool
	requireOTS     bool
	rekorOnline    bool
	rekorLogID     string
	btcSources     []string
	btcHeadersFile string
}

// listAnchors returns the anchors of checkpoints from fromSize on, in
// checkpoint size order.
func (v *verifier) listAnchors(ctx context.Context, fromSize int64) ([]anchorView, error) {
	var all []anchorView
	for {
		var page []anchorView
		if err := v.f.api(ctx, "/anchors", queryOf("from_size", itoa(fromSize), "limit", "200"), &page); err != nil {
			return nil, err
		}
		for i, a := range page {
			if a.CheckpointSize < fromSize || i > 0 && a.CheckpointSize < page[i-1].CheckpointSize {
				return nil, incompletef("the anchors from size %d are not in checkpoint order", fromSize)
			}
		}
		if len(page) < 200 {
			return append(all, page...), nil
		}
		// A full page: keep the sizes it holds completely and go on from
		// its last size.
		last := page[len(page)-1].CheckpointSize
		if last == fromSize {
			return nil, incompletef("checkpoint %d has more than 200 anchors", last)
		}
		for _, a := range page {
			if a.CheckpointSize < last {
				all = append(all, a)
			}
		}
		fromSize = last
	}
}

// checkAnchors is step 4 of verify-log.
func (v *verifier) checkAnchors(ctx context.Context, opts anchorOptions) []anchorView {
	if opts.mode == "none" {
		v.rep.info("anchors", "not checked (--anchors none)")
		return nil
	}
	logID := opts.rekorLogID
	switch {
	case v.state.Rekor == nil:
		v.rep.fail("rekor log", "the genesis keys entry names no Rekor instance")
		return nil
	case v.state.Rekor.LogID != logID:
		v.rep.fail("rekor log", "the genesis keys entry names Rekor log %s, not the pinned %s: this log is not anchored to the pinned Rekor instance", v.state.Rekor.LogID, logID)
		return nil
	}
	v.rep.ok("rekor log", "the genesis keys entry names the pinned Rekor log %s", logID)

	// --anchors new checks the anchors of checkpoints after the last
	// anchored one, and the UTC days after the last one earlier runs found
	// anchored: those before were checked then.
	fromSize, checkedThrough := int64(0), int64(-1)
	if opts.mode == "new" {
		fromSize = v.state.LastAnchoredSize + 1
		if v.state.LastAnchoredSize > 0 {
			checkedThrough = v.state.LastAnchoredDay
		}
	}
	anchors, err := v.listAnchors(ctx, fromSize)
	if err != nil {
		v.rep.record("anchors", err)
		return nil
	}
	headers := v.btcHeaders(opts)
	bySize := map[int64][]anchorView{}
	var sizes []int64
	for _, a := range anchors {
		if _, ok := bySize[a.CheckpointSize]; !ok {
			sizes = append(sizes, a.CheckpointSize)
		}
		bySize[a.CheckpointSize] = append(bySize[a.CheckpointSize], a)
	}
	// A UTC day is covered by a verified anchor made on it, by the time an
	// external party vouches for: Rekor's signed integration time or the
	// time of the Bitcoin block. The checkpoints' own times are only what
	// the server reports.
	covered := map[int64]bool{}
	for _, size := range sizes {
		if size > v.cp.Size {
			v.rep.info("anchors", "the anchors of checkpoint %d are newer than the verified tree", size)
			continue
		}
		c, ok := v.anchoredCheckpoint(ctx, size)
		if !ok {
			continue
		}
		digest := sha256.Sum256([]byte(c.Note))
		for _, a := range bySize[size] {
			check := fmt.Sprintf("anchor %d (%s, checkpoint %d)", a.ID, a.Kind, size)
			if a.Digest != hex.EncodeToString(digest[:]) {
				v.rep.fail(check, "the anchored digest %s is not SHA-256 of the signed checkpoint %s", a.Digest, hex.EncodeToString(digest[:]))
				continue
			}
			var anchoredAt int64
			switch a.Kind {
			case anchorKindRekor:
				anchoredAt = v.checkRekorAnchor(ctx, check, a, digest, size, opts)
			case anchorKindOTS:
				anchoredAt = v.checkOTSAnchor(ctx, check, a, digest, headers, opts)
			default:
				v.rep.warn(check, "unknown anchor kind")
			}
			if anchoredAt > 0 {
				day := anchoredAt / 86400
				covered[day] = true
				v.state.LastAnchoredSize = max(v.state.LastAnchoredSize, size)
				v.state.LastAnchoredDay = max(v.state.LastAnchoredDay, day)
			}
		}
	}
	v.checkCoverage(ctx, opts, fromSize, checkedThrough, covered)
	return anchors
}

// anchoredCheckpoint fetches the checkpoint of size, checks its signature
// with the keys trusted at that size and its consistency with the latest
// checkpoint.
func (v *verifier) anchoredCheckpoint(ctx context.Context, size int64) (checkpoint, bool) {
	check := fmt.Sprintf("anchored checkpoint %d", size)
	var view checkpointView
	if err := v.f.api(ctx, "/checkpoints/"+itoa(size), nil, &view); err != nil {
		v.rep.record(check, err)
		return checkpoint{}, false
	}
	c, err := parseCheckpoint(view)
	if err == nil && (c.Size != size || c.Origin != v.origin) {
		err = fmt.Errorf("the server returned checkpoint %d of %s for checkpoint %d", c.Size, c.Origin, size)
	}
	if err == nil {
		_, err = checkpointSigners(c, keysAt(v.state.LogKeys, size))
	}
	if err == nil {
		err = v.consistent(ctx, c.Size, c.Root, v.cp.Size, v.cp.Root)
	}
	if err != nil {
		v.rep.record(check, err)
		return checkpoint{}, false
	}
	return c, true
}

// checkRekorAnchor verifies a Rekor anchor of the checkpoint of size and
// returns Rekor's signed integration time, or 0 when it does not verify.
// The online check asks the Rekor instance the genesis keys entry names:
// the anchor's listed target is only what the server reports.
func (v *verifier) checkRekorAnchor(ctx context.Context, check string, a anchorView, digest [32]byte, size int64, opts anchorOptions) int64 {
	if a.Status != anchorConfirmed {
		v.rep.pending(check, "Rekor anchor %s at %s", a.Status, a.Target)
		return 0
	}
	var receipt rekorReceipt
	if err := decodeJSON(a.Receipt, &receipt); err != nil {
		v.rep.fail(check, "the Rekor receipt does not decode: %s", err.Error())
		return 0
	}
	if err := verifyRekorReceipt(receipt, digest, keysAt(v.state.AnchorKeys, size), opts.rekorLogID); err != nil {
		v.rep.fail(check, "%s", err.Error())
		return 0
	}
	if !rawResponseMatches(receipt) {
		v.rep.fail(check, "the stored raw Rekor reply does not hold the receipt's entry")
		return 0
	}
	v.rep.ok(check, "Rekor entry %s (log index %d) integrated at %s", receipt.UUID, receipt.LogIndex, utc(receipt.IntegratedTime))
	if opts.rekorOnline {
		detail, err := checkRekorOnline(ctx, v.f, v.state.Rekor.URL, receipt, digest, keysAt(v.state.AnchorKeys, size), opts.rekorLogID)
		if err != nil {
			v.rep.record(check+" online", err)
			return 0
		}
		v.rep.ok(check+" online", "%s", detail)
	}
	return receipt.IntegratedTime
}

// checkOTSAnchor verifies an OpenTimestamps anchor and returns the time of
// the Bitcoin block it is confirmed in, or 0 when it is not. A proof listed
// as failed (given up unconfirmed) is checked like a pending one: it may
// still hold an attestation, and --require-ots fails it when it does not.
func (v *verifier) checkOTSAnchor(ctx context.Context, check string, a anchorView, digest [32]byte, headers btcHeaders, opts anchorOptions) int64 {
	if a.Status != anchorConfirmed && a.Status != anchorPending && a.Status != anchorFailed {
		v.rep.warn(check, "OpenTimestamps anchor %s at %s", a.Status, a.Target)
		return 0
	}
	var receipt otsReceipt
	if err := decodeJSON(a.Receipt, &receipt); err != nil {
		v.rep.fail(check, "the OpenTimestamps receipt does not decode: %s", err.Error())
		return 0
	}
	timestamp, err := decodeBase64(receipt.TimestampB64)
	if err != nil {
		v.rep.fail(check, "the OpenTimestamps timestamp is not base64")
		return 0
	}
	result, err := verifyOTSTimestamp(ctx, timestamp, digest[:], headers)
	if err != nil {
		v.rep.record(check, err)
		return 0
	}
	if result.Block != nil {
		v.rep.ok(check, "in Bitcoin block %d (%s) of %s, headers from %s", result.Block.Height, result.Block.Hash, utc(result.Block.Time), strings.Join(result.Block.Sources, ", "))
		return result.Block.Time
	}
	if a.Status == anchorConfirmed {
		v.rep.fail(check, "listed as confirmed, but the proof holds no Bitcoin attestation")
		return 0
	}
	age := v.deps.now().Sub(time.Unix(receipt.SubmittedAt, 0))
	if opts.requireOTS && age > otsUnconfirmedAfter {
		v.rep.fail(check, "still unconfirmed %s after its submission to %s (listed as %s)", age.Truncate(time.Minute), receipt.Calendar, a.Status)
		return 0
	}
	if a.Status == anchorFailed {
		v.rep.warn(check, "given up unconfirmed by the log; the proof is pending at %s", strings.Join(result.Pending, ", "))
		return 0
	}
	v.rep.pending(check, "pending at %s", strings.Join(result.Pending, ", "))
	return 0
}

// btcHeaders returns the header source of the run.
func (v *verifier) btcHeaders(opts anchorOptions) btcHeaders {
	if opts.btcHeadersFile != "" {
		headers, err := loadOfflineHeaders(opts.btcHeadersFile)
		if err != nil {
			return failingHeaders{err: err}
		}
		return headers
	}
	sources := opts.btcSources
	if len(sources) == 0 {
		sources = defaultBTCSources
	}
	return esploraHeaders{f: v.f, sources: sources}
}

// failingHeaders reports why no header source is available.
type failingHeaders struct {
	err error
}

func (h failingHeaders) header(context.Context, uint64) ([]byte, string, []string, error) {
	return nil, "", nil, h.err
}

// checkCoverage lists the UTC days without a verified anchor from the day
// of the first checkpoint of the range, or the day after checkedThrough
// when that is later, to the day before the latest checkpoint's (which may
// still be waiting for its anchor). The checkpoint days are what the
// server reports; covered holds the days external parties vouch for.
func (v *verifier) checkCoverage(ctx context.Context, opts anchorOptions, fromSize, checkedThrough int64, covered map[int64]bool) {
	var first []checkpointView
	if err := v.f.api(ctx, "/checkpoints", queryOf("after_size", itoa(max(fromSize-1, 0)), "limit", "1"), &first); err != nil {
		v.rep.record("anchor coverage", err)
		return
	}
	if len(first) == 0 || first[0].TreeSize > v.cp.Size {
		v.rep.ok("anchor coverage", "no checkpoint in the range")
		return
	}
	firstDay, endDay := max(first[0].CreatedAt/86400, checkedThrough+1), v.cp.CreatedAt/86400
	if endDay <= firstDay {
		v.rep.ok("anchor coverage", "no UTC day before the latest checkpoint's day %s is left to check", date(endDay))
		return
	}
	if endDay-firstDay > maxCoverageDays {
		v.rep.record("anchor coverage", incompletef("the checkpoints from %s to %s span more than %d UTC days", date(firstDay), date(endDay), maxCoverageDays))
		return
	}
	var missing []string
	for day := firstDay; day < endDay; day++ {
		if !covered[day] {
			missing = append(missing, date(day))
		}
	}
	if len(missing) > maxListedDaysShown {
		missing = append(missing[:maxListedDaysShown], fmt.Sprintf("and %d more days", len(missing)-maxListedDaysShown))
	}
	switch {
	case len(missing) == 0:
		v.rep.ok("anchor coverage", "every UTC day from %s through %s has a verified anchor", date(firstDay), date(endDay-1))
	case opts.requireAnchors:
		v.rep.fail("anchor coverage", "no verified anchor on %s", strings.Join(missing, ", "))
	default:
		v.rep.warn("anchor coverage", "no verified anchor on %s", strings.Join(missing, ", "))
	}
}

// date is the UTC date of a day number (days since the Unix epoch).
func date(day int64) string { return time.Unix(day*86400, 0).UTC().Format(time.DateOnly) }

func utc(unix int64) string { return time.Unix(unix, 0).UTC().Format(time.RFC3339) }

// ---------------------------------------------------------------------------
// The full scan (verify-log step 5)
// ---------------------------------------------------------------------------

// fullScan is the state of the semantic rules over the whole log.
type fullScan struct {
	origin   string
	entries  []*logEntry
	commits  map[string]*batchCommitBody
	revealed map[string]int64
	uses     map[string][]int64
	problems []string
}

func (s *fullScan) lookup(index int64) (*logEntry, error) {
	if index < 0 || index >= int64(len(s.entries)) || s.entries[index] == nil {
		return nil, fmt.Errorf("entry %d is not available", index)
	}
	return s.entries[index], nil
}

func (s *fullScan) problem(err error) {
	if err != nil && len(s.problems) < maxReportedProblems {
		s.problems = append(s.problems, err.Error())
	}
}

// checkFull is step 5 of verify-log: every entry of the tree, its bytes,
// the root rebuilt from them and the semantic rules.
func (v *verifier) checkFull(ctx context.Context, walkFrom int64, anchors []anchorView, anchorsListed bool) {
	s := &fullScan{origin: v.origin, commits: map[string]*batchCommitBody{}, revealed: map[string]int64{}, uses: map[string][]int64{}}
	var tree memoryTree
	var lastTime int64
	err := v.listViews(ctx, 0, v.cp.Size, "", "", func(view entryView) error {
		if view.Index != int64(len(s.entries)) {
			return incompletef("the full listing skipped from entry %d to %d", len(s.entries), view.Index)
		}
		e, err := parseEntry(view)
		if err != nil {
			s.problem(err)
			leaf := tlog.RecordHash([]byte(view.CanonicalJSON))
			s.entries = append(s.entries, nil)
			return tree.addLeafHash(leaf)
		}
		if e.Time < lastTime {
			s.problem(fmt.Errorf("entry %d has time %d, before the previous entry's %d", e.Index, e.Time, lastTime))
		}
		lastTime = max(lastTime, e.Time)
		s.entries = append(s.entries, e)
		if e.Index >= walkFrom && e.Type == typeKeys && !slices.Contains(v.keysSeen, e.Index) {
			s.problem(fmt.Errorf("keys entry %d was left out of the keys listing", e.Index))
		}
		s.check(e)
		return tree.addLeafHash(e.Leaf)
	})
	if err != nil {
		v.rep.record("full scan", err)
		return
	}
	if int64(len(s.entries)) != v.cp.Size {
		v.rep.record("full scan", incompletef("the listing held %d entries for a tree of size %d", len(s.entries), v.cp.Size))
		return
	}
	root, err := tree.root()
	if err != nil || root != v.cp.Root {
		v.rep.fail("full scan", "the %d entries hash to another root than the checkpoint's", len(s.entries))
		return
	}
	v.rep.ok("full scan", "the %d entries hash to the checkpoint's root", len(s.entries))
	for batchID, audits := range s.uses {
		if c := s.commits[batchID]; c != nil && len(audits) > c.MaxUses {
			s.problem(fmt.Errorf("batch %s was used by %d e2e and confirm audits %v, more than its max_uses %d", batchID, len(audits), audits, c.MaxUses))
		}
	}
	if anchorsListed {
		for _, e := range s.entries {
			if e != nil && e.Type == typeAnchor {
				s.problem(v.checkAnchorEntry(ctx, e, anchors))
			}
		}
	}
	slices.Sort(s.problems)
	if len(s.problems) > 0 {
		v.rep.fail("entry rules", "%s", strings.Join(s.problems, "; "))
		return
	}
	v.rep.ok("entry rules", "every entry is canonical, and every citation, batch use, method hash and evaluation interval checks out")
}

// check applies the rules of one entry, in log order.
func (s *fullScan) check(e *logEntry) {
	switch e.Type {
	case typeKeys:
		// The key walk checked the keys entries it was served; this checks
		// every one, also those an earlier run's keys listing left out.
		_, err := checkKeysEntry(e, s.origin)
		s.problem(err)
	case typeMethod:
		s.problem(checkMethodEntry(e))
	case typeBatchCommit:
		var c batchCommitBody
		if err := e.body(&c); err != nil {
			s.problem(err)
			return
		}
		if s.commits[c.BatchID] != nil {
			s.problem(fmt.Errorf("batch %s is committed twice (entry %d)", c.BatchID, e.Index))
		}
		s.commits[c.BatchID] = &c
	case typeBatchReveal:
		var r batchRevealBody
		if err := e.body(&r); err != nil {
			s.problem(err)
			return
		}
		commit, err := citedEntry(s.lookup, r.CommitLogIndex, e.Index, typeBatchCommit, "batch_commit entry")
		if err == nil {
			_, err = checkBatchPair(commit, e)
		}
		s.problem(err)
		if _, ok := s.revealed[r.BatchID]; !ok {
			s.revealed[r.BatchID] = e.Index
		}
	case typeAudit:
		a, err := checkAuditEntry(e, s.lookup)
		if err != nil {
			s.problem(err)
			return
		}
		for _, b := range a.Batches {
			if at, ok := s.revealed[b.BatchID]; ok {
				s.problem(fmt.Errorf("audit entry %d (%s) cites batch %s, revealed in entry %d before it", e.Index, a.Kind, b.BatchID, at))
			}
			if countsAgainstUses(a.Kind) {
				s.uses[b.BatchID] = append(s.uses[b.BatchID], e.Index)
			}
		}
	case typeDrift:
		s.problem(checkDriftEntry(e, s.lookup))
	case typeStateChange:
		s.problem(checkStateChangeEntry(e, s.lookup))
	case typeEval:
		s.problem(checkEvalEntry(e, s.lookup))
	case typeAnnotation:
		var a annotationBody
		if err := e.body(&a); err != nil {
			s.problem(err)
			return
		}
		if a.TargetLogIndex < 0 || a.TargetLogIndex >= e.Index {
			s.problem(fmt.Errorf("annotation entry %d is about entry %d, which is not an earlier entry", e.Index, a.TargetLogIndex))
		}
	case typeExternalSubmission, typeSentinelReveal:
		s.problem(fmt.Errorf("entry %d has the reserved type %s", e.Index, e.Type))
	}
}

// checkAnchorEntry checks that an anchor entry states what the log's
// anchors and checkpoints show.
func (v *verifier) checkAnchorEntry(ctx context.Context, e *logEntry, anchors []anchorView) error {
	var body anchorBody
	if err := e.body(&body); err != nil {
		return err
	}
	if body.CheckpointSize <= 0 || body.CheckpointSize > e.Index {
		return fmt.Errorf("anchor entry %d anchors checkpoint %d, which is not an earlier tree", e.Index, body.CheckpointSize)
	}
	var view checkpointView
	if err := v.f.api(ctx, "/checkpoints/"+itoa(body.CheckpointSize), nil, &view); err != nil {
		return err
	}
	c, err := parseCheckpoint(view)
	if err != nil {
		return err
	}
	if _, err := checkpointSigners(c, keysAt(v.state.LogKeys, c.Size)); err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(c.Note))
	if body.CheckpointSHA256 != hex.EncodeToString(digest[:]) {
		return fmt.Errorf("anchor entry %d states the digest %s, not SHA-256 of checkpoint %d", e.Index, body.CheckpointSHA256, body.CheckpointSize)
	}
	var rekorFound bool
	otsFound := map[string]int64{}
	for _, a := range anchors {
		if a.CheckpointSize != body.CheckpointSize || a.Digest != body.CheckpointSHA256 {
			continue
		}
		switch a.Kind {
		case anchorKindRekor:
			var r rekorReceipt
			if body.Rekor != nil && a.Status == anchorConfirmed && a.Target == body.Rekor.URL && decodeJSON(a.Receipt, &r) == nil &&
				r.UUID == body.Rekor.UUID && r.LogIndex == body.Rekor.LogIndex && r.IntegratedTime == body.Rekor.IntegratedTime {
				rekorFound = true
			}
		case anchorKindOTS:
			var r otsReceipt
			if decodeJSON(a.Receipt, &r) == nil {
				otsFound[a.Target] = r.SubmittedAt
			}
		}
	}
	if body.Rekor != nil && !rekorFound {
		return fmt.Errorf("anchor entry %d states a Rekor anchor of checkpoint %d that the log's anchors do not hold", e.Index, body.CheckpointSize)
	}
	for _, o := range body.OTS {
		if at, ok := otsFound[o.Calendar]; !ok || at != o.SubmittedAt {
			return fmt.Errorf("anchor entry %d states an OpenTimestamps submission to %s that the log's anchors do not hold", e.Index, o.Calendar)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// verify-entry
// ---------------------------------------------------------------------------

// verifyEntry is verify-entry after the trust steps.
func (v *verifier) verifyEntry(ctx context.Context, index int64, deep bool) {
	check := "entry " + strconv.FormatInt(index, 10)
	e, err := v.fetchEntry(ctx, index)
	if err != nil {
		v.rep.record(check, err)
		return
	}
	v.rep.Entry = rawJSON(e.Canonical)
	v.rep.ok(check, "a canonical %s entry with leaf hash %s, included in the tree of size %d", e.Type, hex.EncodeToString(e.Leaf[:]), v.cp.Size)
	lookup := func(i int64) (*logEntry, error) {
		if !deep {
			return nil, errNotDeep
		}
		return v.fetchEntry(ctx, i)
	}
	var ruleErr error
	switch e.Type {
	case typeKeys:
		_, ruleErr = checkKeysEntry(e, v.origin)
	case typeMethod:
		ruleErr = checkMethodEntry(e)
	case typeBatchReveal:
		var r batchRevealBody
		if ruleErr = e.body(&r); ruleErr == nil {
			var commit *logEntry
			if commit, ruleErr = v.fetchEntry(ctx, r.CommitLogIndex); ruleErr == nil {
				_, ruleErr = checkBatchPair(commit, e)
			}
		}
	case typeEval:
		if deep {
			ruleErr = checkEvalEntry(e, lookup)
		} else {
			var body evalBody
			if ruleErr = e.body(&body); ruleErr == nil {
				ruleErr = checkEvalOwn(e.Index, &body)
			}
		}
	case typeAudit:
		var a auditBody
		if ruleErr = e.body(&a); ruleErr == nil {
			ruleErr = checkAuditOwn(e.Index, &a)
		}
		if ruleErr == nil && deep {
			ruleErr = v.checkAuditDeep(ctx, e, lookup)
		}
	case typeDrift:
		if deep {
			ruleErr = checkDriftEntry(e, lookup)
		}
	case typeStateChange:
		if deep {
			ruleErr = checkStateChangeEntry(e, lookup)
		}
	}
	if ruleErr != nil {
		v.rep.record(check+" rules", ruleErr)
		return
	}
	if deep {
		v.rep.ok(check+" rules", "the entry and every entry it cites check out")
	} else {
		v.rep.ok(check+" rules", "the entry's own rules check out (--deep also checks what it cites)")
	}
}

var errNotDeep = errors.New("cited entries are checked with --deep")

// checkAuditDeep applies the audit rules with the cited entries, and
// checks that no batch it used was revealed before it.
func (v *verifier) checkAuditDeep(ctx context.Context, e *logEntry, lookup entryLookup) error {
	a, err := checkAuditEntry(e, lookup)
	if err != nil {
		return err
	}
	for _, b := range a.Batches {
		var early []int64
		err := v.listViews(ctx, 0, e.Index, typeBatchReveal, "batch:"+b.BatchID, func(view entryView) error {
			early = append(early, view.Index)
			return nil
		})
		if err != nil {
			return err
		}
		if len(early) > 0 {
			return fmt.Errorf("audit entry %d cites batch %s, revealed in entry %d before it", e.Index, b.BatchID, early[0])
		}
	}
	return nil
}
