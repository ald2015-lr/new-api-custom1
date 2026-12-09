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
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/sumdb/note"
	"golang.org/x/mod/sumdb/tlog"
)

// The tests verify testdata/log_v1.json, the synthetic log that
// TestTransparencyLogGoldenFixture (service/fingerprint) builds with the
// service code, served by an in-memory gateway, Rekor and Esplora. Variants
// edit the fixture and re-sign it with its test-only keys as the service
// would.

const testBaseURL = "https://log.example.test"

// What the golden log holds where (TestTransparencyLogGoldenFixture).
const (
	fxFirstCommit  = 5  // batch_commit of the batch the audits use (k1)
	fxSecondCommit = 6  // batch_commit of k2, never used
	fxFirstAnchor  = 7  // anchor entry of checkpoint 7
	fxE2EAudit     = 8  // e2e audit of k1
	fxConfirmAudit = 9  // its confirm audit
	fxChannelAudit = 10 // channel audit of k1
	fxStateChange  = 11
	fxDrift        = 13
	fxAnnotation   = 14
	fxAddKey       = 15 // keys: add_log_key
	fxRetireKey    = 16 // keys: retire_log_key
	fxReveal       = 17 // batch_reveal of k1
	fxSoloKey1     = 15 // the last checkpoint signed by the first key alone
	fxDualSigned   = 16 // the checkpoint signed by both keys
	fxLatest       = 19
)

// The evaluation part of the golden log, after checkpoint 19: method v2
// with evaluation criteria; the annotation that registers the scenario
// manifest on it; checkpoint 21, the source checkpoint of a lab bundle of
// this log (testdata/eval_bundle_same_origin.json); that bundle's five eval
// entries, one per key in key order (honest, honest/kbf, honest/l1,
// probe_aware, substitute_downgrade); the five of a bundle from another log
// (testdata/eval_bundle_cross_origin.json); checkpoint 31.
const (
	fxEvalMethod      = 19
	fxEvalManifest    = 20
	fxEvalSource      = 21
	fxSameOriginEval  = 21
	fxCrossOriginEval = 26
	fxEvalLatest      = 31
)

const (
	sameOriginBundle  = "eval_bundle_same_origin.json"
	crossOriginBundle = "eval_bundle_cross_origin.json"
)

type fixtureKey struct {
	VKey string `json:"vkey"`
	SKey string `json:"skey"`
}

type rekorOnlineFixture struct {
	UUID          string                `json:"uuid"`
	EntryReplyB64 string                `json:"entry_reply_b64"`
	FirstSize     int64                 `json:"first_size"`
	LastSize      int64                 `json:"last_size"`
	Proof         rekorConsistencyReply `json:"proof"`
}

// logFixture is testdata/log_v1.json.
type logFixture struct {
	Description string `json:"description"`
	Origin      string `json:"origin"`
	TestOnly    struct {
		LogKeys    []fixtureKey `json:"log_keys"`
		RekorLogID string       `json:"rekor_log_id"`
		RekorURL   string       `json:"rekor_url"`
		BTCSources []string     `json:"btc_sources"`
		ExportedAt int64        `json:"exported_at"`
	} `json:"test_only"`
	Checkpoints       []checkpointView       `json:"checkpoints"`
	Subjects          []string               `json:"subjects"`
	Entries           []entryView            `json:"entries"`
	InclusionProofs   []inclusionProofView   `json:"inclusion_proofs"`
	ConsistencyProofs []consistencyProofView `json:"consistency_proofs"`
	Anchors           []anchorView           `json:"anchors"`
	PubKeys           rawJSON                `json:"pubkeys"`
	BTCHeaders        map[string]string      `json:"btc_headers"`
	RekorOnline       []rekorOnlineFixture   `json:"rekor_online"`
}

// loadFixture loads the golden log as of checkpoint 19, before its
// evaluation part.
func loadFixture(t *testing.T) *logFixture {
	t.Helper()
	return loadFixtureAt(t, fxLatest)
}

// loadFixtureAt loads the golden log as it stood at its checkpoint of size
// view: the entries, checkpoints, proofs and anchors of that tree.
func loadFixtureAt(t *testing.T, view int64) *logFixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "log_v1.json"))
	require.NoError(t, err)
	var fx logFixture
	require.NoError(t, decodeJSONStrict(data, &fx))
	// The fx* positions the tests edit; TestTransparencyLogGoldenFixture
	// pins the whole layout.
	require.Len(t, fx.Entries, fxEvalLatest)
	types := map[int64]string{fxFirstCommit: typeBatchCommit, fxSecondCommit: typeBatchCommit, fxFirstAnchor: typeAnchor,
		fxE2EAudit: typeAudit, fxConfirmAudit: typeAudit, fxChannelAudit: typeAudit, fxStateChange: typeStateChange, fxDrift: typeDrift,
		fxAnnotation: typeAnnotation, fxAddKey: typeKeys, fxRetireKey: typeKeys, fxReveal: typeBatchReveal, fxEvalMethod: typeMethod}
	for index := int64(fxSameOriginEval); index < fxEvalLatest; index++ {
		types[index] = typeEval
	}
	for index, typ := range types {
		require.Equal(t, typ, fx.Entries[index].Type, "entry %d", index)
	}
	fx.Entries, fx.Subjects = fx.Entries[:view], fx.Subjects[:view]
	fx.Checkpoints = slices.DeleteFunc(fx.Checkpoints, func(c checkpointView) bool { return c.TreeSize > view })
	fx.InclusionProofs = slices.DeleteFunc(fx.InclusionProofs, func(p inclusionProofView) bool { return p.TreeSize > view })
	fx.ConsistencyProofs = slices.DeleteFunc(fx.ConsistencyProofs, func(p consistencyProofView) bool { return p.NewSize > view })
	fx.Anchors = slices.DeleteFunc(fx.Anchors, func(a anchorView) bool { return a.CheckpointSize > view })
	require.NotNil(t, fx.checkpoint(view), "the golden log has no checkpoint of size %d", view)
	return &fx
}

func (fx *logFixture) key(i int) string { return fx.TestOnly.LogKeys[i].VKey }

func (fx *logFixture) checkpoint(size int64) *checkpointView {
	for i := range fx.Checkpoints {
		if fx.Checkpoints[i].TreeSize == size {
			return &fx.Checkpoints[i]
		}
	}
	return nil
}

func (fx *logFixture) inclusionProof(index, size int64) inclusionProofView {
	for _, p := range fx.InclusionProofs {
		if p.Index == index && p.TreeSize == size {
			return p
		}
	}
	panic(fmt.Sprintf("no inclusion proof of entry %d in size %d", index, size))
}

func (fx *logFixture) consistencyProof(oldSize, newSize int64) consistencyProofView {
	for _, p := range fx.ConsistencyProofs {
		if p.OldSize == oldSize && p.NewSize == newSize {
			return p
		}
	}
	panic(fmt.Sprintf("no consistency proof of %d → %d", oldSize, newSize))
}

// keysListing is a page of the keys entries at indexes, as a server that
// leaves others out would serve it.
func (fx *logFixture) keysListing(view int64, indexes ...int64) entriesPage {
	page := entriesPage{NextFrom: -1, TreeSize: view}
	for _, index := range indexes {
		page.Entries = append(page.Entries, fx.Entries[index])
	}
	return page
}

// envelopeOf decodes entry index as a generic JSON object.
func (fx *logFixture) envelopeOf(t *testing.T, index int64) map[string]any {
	t.Helper()
	var env map[string]any
	require.NoError(t, decodeJSON([]byte(fx.Entries[index].CanonicalJSON), &env))
	return env
}

func (fx *logFixture) batchID(t *testing.T, commitIndex int64) string {
	t.Helper()
	return fx.envelopeOf(t, commitIndex)["body"].(map[string]any)["batch_id"].(string)
}

// editEnvelope changes entry index and re-canonicalizes it; rebuild makes
// the log consistent again.
func (fx *logFixture) editEnvelope(t *testing.T, index int64, edit func(env map[string]any)) {
	t.Helper()
	env := fx.envelopeOf(t, index)
	edit(env)
	canonical, err := canonicalJSON(env)
	require.NoError(t, err)
	fx.Entries[index].CanonicalJSON = string(canonical)
}

// editEntry is editEnvelope of the body.
func (fx *logFixture) editEntry(t *testing.T, index int64, edit func(body map[string]any)) {
	t.Helper()
	fx.editEnvelope(t, index, func(env map[string]any) { edit(env["body"].(map[string]any)) })
}

// appendEntry appends a copy of entry from, under subject and one second
// after the last entry, with its body changed by edit.
func (fx *logFixture) appendEntry(t *testing.T, from int64, subject string, edit func(body map[string]any)) int64 {
	t.Helper()
	env := fx.envelopeOf(t, from)
	edit(env["body"].(map[string]any))
	last := fx.Entries[len(fx.Entries)-1]
	env["time"] = last.CreatedAt + 1
	canonical, err := canonicalJSON(env)
	require.NoError(t, err)
	index := int64(len(fx.Entries))
	fx.Entries = append(fx.Entries, entryView{Index: index, Type: env["type"].(string), CanonicalJSON: string(canonical), CreatedAt: last.CreatedAt + 1})
	fx.Subjects = append(fx.Subjects, subject)
	return index
}

// addCheckpoint adds a checkpoint of the whole tree, a minute after the
// last entry, and rebuilds.
func (fx *logFixture) addCheckpoint(t *testing.T) int64 {
	t.Helper()
	size := int64(len(fx.Entries))
	fx.Checkpoints = append(fx.Checkpoints, checkpointView{TreeSize: size, CreatedAt: fx.Entries[size-1].CreatedAt + 60})
	fx.rebuild(t)
	return size
}

// keysAt returns the log keys of the newest keys entry inside a tree.
func (fx *logFixture) keysAt(t *testing.T, size int64) []string {
	t.Helper()
	for i := size - 1; i >= 0; i-- {
		if fx.Entries[i].Type == typeKeys {
			var keys []string
			for _, k := range fx.envelopeOf(t, i)["body"].(map[string]any)["log_verifier_keys"].([]any) {
				keys = append(keys, k.(string))
			}
			return keys
		}
	}
	t.Fatalf("no keys entry in the tree of size %d", size)
	return nil
}

// signWithUnknownKey replaces the signatures of c with one by a key the log
// never listed.
func (fx *logFixture) signWithUnknownKey(t *testing.T, c *checkpointView) {
	t.Helper()
	skey, _, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{9}, 32)), fx.Origin)
	require.NoError(t, err)
	signer, err := note.NewSigner(skey)
	require.NoError(t, err)
	text, _, _ := strings.Cut(c.SignedNote, "\n\n")
	signed, err := note.Sign(&note.Note{Text: text + "\n"}, signer)
	require.NoError(t, err)
	c.SignedNote = string(signed)
}

func hexHashes(hashes []tlog.Hash) []string {
	out := make([]string, len(hashes))
	for i, h := range hashes {
		out[i] = hex.EncodeToString(h[:])
	}
	return out
}

// rebuild recomputes what the log serves from its entries, as the service
// does: the leaf hashes, every checkpoint signed by the keys of the newest
// keys entry inside its tree (Ed25519 is deterministic, so an unchanged
// tree keeps its exact note), and every inclusion and consistency proof.
func (fx *logFixture) rebuild(t *testing.T) {
	t.Helper()
	var tree memoryTree
	for i := range fx.Entries {
		leaf := tlog.RecordHash([]byte(fx.Entries[i].CanonicalJSON))
		fx.Entries[i].LeafHash = hex.EncodeToString(leaf[:])
		require.NoError(t, tree.addLeafHash(leaf))
	}
	skeys := map[string]string{}
	for _, k := range fx.TestOnly.LogKeys {
		skeys[k.VKey] = k.SKey
	}
	fx.InclusionProofs, fx.ConsistencyProofs = nil, nil
	for i := range fx.Checkpoints {
		c := &fx.Checkpoints[i]
		root, err := tlog.TreeHash(c.TreeSize, &tree)
		require.NoError(t, err)
		var signers []note.Signer
		for _, vkey := range fx.keysAt(t, c.TreeSize) {
			signer, err := note.NewSigner(skeys[vkey])
			require.NoError(t, err)
			signers = append(signers, signer)
		}
		text := fmt.Sprintf("%s\n%d\n%s\n", fx.Origin, c.TreeSize, base64.StdEncoding.EncodeToString(root[:]))
		signed, err := note.Sign(&note.Note{Text: text}, signers...)
		require.NoError(t, err)
		c.RootHash, c.SignedNote = hex.EncodeToString(root[:]), string(signed)
		for index := range c.TreeSize {
			proof, err := tlog.ProveRecord(c.TreeSize, index, &tree)
			require.NoError(t, err)
			fx.InclusionProofs = append(fx.InclusionProofs, inclusionProofView{Index: index, TreeSize: c.TreeSize, LeafHash: fx.Entries[index].LeafHash,
				Hashes: hexHashes(proof)})
		}
		for _, older := range fx.Checkpoints[:i] {
			proof, err := tlog.ProveTree(c.TreeSize, older.TreeSize, &tree)
			require.NoError(t, err)
			fx.ConsistencyProofs = append(fx.ConsistencyProofs, consistencyProofView{OldSize: older.TreeSize, NewSize: c.TreeSize, Hashes: hexHashes(proof)})
		}
	}
}

// fakeNet serves the fixture: the gateway's public log endpoints as they
// stood when the checkpoint of size view was the latest (hidden checkpoints
// are not served), Rekor's later replies and two Esplora header sources.
type fakeNet struct {
	t       *testing.T
	fx      *logFixture
	view    int64
	hidden  map[int64]bool
	headers map[string]map[string]string // Esplora host → height → header hex
	// blockHashes replaces the block hash the Esplora sources serve for a
	// height (they then serve the height's header for that hash).
	blockHashes map[string]string
	// override replaces the data the log serves for one request, keyed by
	// its path under the API prefix and its query ("/entries/8",
	// "/proof/consistency?new=19&old=15").
	override map[string]any
	// authorized counts the requests with an Authorization header by host.
	authorized map[string]int
}

func newFakeNet(t *testing.T, fx *logFixture, view int64) *fakeNet {
	n := &fakeNet{t: t, fx: fx, view: view, hidden: map[int64]bool{}, headers: map[string]map[string]string{}, blockHashes: map[string]string{},
		override: map[string]any{}, authorized: map[string]int{}}
	for _, source := range fx.TestOnly.BTCSources {
		u, err := url.Parse(source)
		require.NoError(t, err)
		n.headers[u.Host] = maps.Clone(fx.BTCHeaders)
	}
	return n
}

func (n *fakeNet) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Authorization") != "" {
		n.authorized[r.URL.Host]++
	}
	rekor, err := url.Parse(n.fx.TestOnly.RekorURL)
	require.NoError(n.t, err)
	w := httptest.NewRecorder()
	switch {
	case r.URL.Host == "log.example.test":
		n.serveLog(w, r)
	case r.URL.Host == rekor.Host:
		n.serveRekor(w, r)
	case n.headers[r.URL.Host] != nil:
		n.serveEsplora(w, r)
	default:
		return nil, fmt.Errorf("no route to host %s", r.URL.Host)
	}
	res := w.Result()
	res.Request = r
	return res, nil
}

func (n *fakeNet) served(size int64) bool { return size <= n.view && !n.hidden[size] }

func (n *fakeNet) serveLog(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, apiPrefix)
	q := r.URL.Query()
	number := func(name string) int64 {
		v, _ := strconv.ParseInt(q.Get(name), 10, 64)
		return v
	}
	reply := func(data any) {
		text, err := encodeJSON(map[string]any{"success": true, "message": "", "data": data})
		require.NoError(n.t, err)
		_, _ = w.Write(text)
	}
	refuse := func(status int, message string) {
		text, err := encodeJSON(map[string]any{"success": false, "message": message})
		require.NoError(n.t, err)
		w.WriteHeader(status)
		_, _ = w.Write(text)
	}
	key := path
	if r.URL.RawQuery != "" {
		key += "?" + r.URL.RawQuery
	}
	if data, found := n.override[key]; ok && found {
		reply(data)
		return
	}
	switch {
	case !ok:
		refuse(http.StatusNotFound, "not found")
	case path == "/checkpoint":
		if c := n.fx.checkpoint(n.view); c != nil {
			reply(c)
			return
		}
		refuse(http.StatusServiceUnavailable, "Wait for the next transparency log checkpoint")
	case path == "/checkpoints":
		out := []checkpointView{}
		for _, c := range n.fx.Checkpoints {
			if c.TreeSize > number("after_size") && n.served(c.TreeSize) && int64(len(out)) < number("limit") {
				out = append(out, c)
			}
		}
		reply(out)
	case strings.HasPrefix(path, "/checkpoints/"):
		size, _ := strconv.ParseInt(strings.TrimPrefix(path, "/checkpoints/"), 10, 64)
		if c := n.fx.checkpoint(size); c != nil && n.served(size) {
			reply(c)
			return
		}
		refuse(http.StatusNotFound, "Checkpoint was not found")
	case path == "/entries":
		from, to := number("from"), number("to")
		if to == 0 {
			to = min(from+1000, n.view)
		}
		if from < 0 || to < from || to > n.view || to-from > 1000 {
			refuse(http.StatusBadRequest, "Log index is out of range")
			return
		}
		page := entriesPage{Entries: []entryView{}, NextFrom: -1, TreeSize: n.view}
		for _, e := range n.fx.Entries[from:to] {
			if (q.Get("type") == "" || e.Type == q.Get("type")) && (q.Get("subject") == "" || n.fx.Subjects[e.Index] == q.Get("subject")) {
				page.Entries = append(page.Entries, e)
			}
		}
		reply(page)
	case strings.HasPrefix(path, "/entries/"):
		index, err := strconv.ParseInt(strings.TrimPrefix(path, "/entries/"), 10, 64)
		if err != nil || index < 0 || index >= n.view {
			refuse(http.StatusBadRequest, "Log index is out of range")
			return
		}
		reply(n.fx.Entries[index])
	case path == "/proof/inclusion":
		for _, p := range n.fx.InclusionProofs {
			if p.Index == number("index") && p.TreeSize == number("size") && n.served(p.TreeSize) {
				reply(p)
				return
			}
		}
		refuse(http.StatusBadRequest, "Log index is out of range")
	case path == "/proof/consistency":
		for _, p := range n.fx.ConsistencyProofs {
			if p.OldSize == number("old") && p.NewSize == number("new") && n.served(p.NewSize) {
				reply(p)
				return
			}
		}
		refuse(http.StatusBadRequest, "Log index is out of range")
	case path == "/anchors":
		out := []anchorView{}
		for _, a := range n.fx.Anchors {
			if a.CheckpointSize >= number("from_size") && int64(len(out)) < number("limit") {
				out = append(out, a)
			}
		}
		reply(out)
	default:
		refuse(http.StatusNotFound, "not found")
	}
}

func (n *fakeNet) serveRekor(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for _, o := range n.fx.RekorOnline {
		if r.URL.Path == "/api/v1/log/entries/"+o.UUID {
			raw, err := base64.StdEncoding.DecodeString(o.EntryReplyB64)
			require.NoError(n.t, err)
			_, _ = w.Write(raw)
			return
		}
		if r.URL.Path == "/api/v1/log/proof" && q.Get("firstSize") == itoa(o.FirstSize) && q.Get("lastSize") == itoa(o.LastSize) {
			text, err := encodeJSON(o.Proof)
			require.NoError(n.t, err)
			_, _ = w.Write(text)
			return
		}
	}
	http.NotFound(w, r)
}

func (n *fakeNet) serveEsplora(w http.ResponseWriter, r *http.Request) {
	headers := n.headers[r.URL.Host]
	servedHash := func(height, text string) string {
		if hash, ok := n.blockHashes[height]; ok {
			return hash
		}
		raw, err := hex.DecodeString(text)
		require.NoError(n.t, err)
		return blockHash(raw)
	}
	if height, ok := strings.CutPrefix(r.URL.Path, "/api/block-height/"); ok {
		if text, found := headers[height]; found {
			_, _ = w.Write([]byte(servedHash(height, text)))
			return
		}
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api/block/"); ok {
		if hash, ok := strings.CutSuffix(rest, "/header"); ok {
			for height, text := range headers {
				if servedHash(height, text) == hash {
					_, _ = w.Write([]byte(text))
					return
				}
			}
		}
	}
	http.NotFound(w, r)
}

// harness runs fpverify against a fakeNet with a trust state and an
// offline headers file in a temporary directory.
type harness struct {
	fx      *logFixture
	n       *fakeNet
	dir     string
	state   string
	headers string
	now     int64
	env     map[string]string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessAt(t, fxLatest)
}

// newHarnessAt is newHarness on the golden log as of its checkpoint of size
// view, at the time of that checkpoint or later.
func newHarnessAt(t *testing.T, view int64) *harness {
	t.Helper()
	fx := loadFixtureAt(t, view)
	dir := t.TempDir()
	h := &harness{fx: fx, n: newFakeNet(t, fx, view), dir: dir, state: filepath.Join(dir, "state", "log.json"),
		now: max(fx.TestOnly.ExportedAt, fx.checkpoint(view).CreatedAt), env: map[string]string{}, headers: filepath.Join(dir, "headers.json")}
	h.writeHeaders(t)
	return h
}

// writeHeaders writes the fixture's Bitcoin headers to the offline headers
// file.
func (h *harness) writeHeaders(t *testing.T) {
	t.Helper()
	text, err := encodeJSON(h.fx.BTCHeaders)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(h.headers, text, 0o600))
}

type runResult struct {
	code   int
	stdout string
	stderr string
}

func (r runResult) String() string { return r.stdout + r.stderr }

func (h *harness) run(args ...string) runResult {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, deps{
		transport: h.n,
		now:       func() time.Time { return time.Unix(h.now, 0) },
		getenv:    func(name string) string { return h.env[name] },
		stdout:    &stdout,
		stderr:    &stderr,
	})
	return runResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// verifyLog runs verify-log with the base URL, the state, the fixture's
// Rekor log id and the offline headers, then extra (a later flag wins).
func (h *harness) verifyLog(extra ...string) runResult {
	return h.run(append([]string{"verify-log", "--base-url", testBaseURL, "--state", h.state, "--rekor-log-id", h.fx.TestOnly.RekorLogID,
		"--btc-headers", h.headers}, extra...)...)
}

// pin verifies the log as of checkpoint view with the first key pinned,
// which must pass, so the state holds that checkpoint.
func (h *harness) pin(t *testing.T, view int64) {
	t.Helper()
	h.n.view = view
	r := h.verifyLog("--vkey", h.fx.key(0), "--anchors", "none")
	require.Equal(t, exitVerified, r.code, r.String())
}

// useEasyBitcoinTargets accepts the regtest target the fixture's headers
// claim, for the test.
func useEasyBitcoinTargets(t *testing.T) {
	t.Helper()
	previous := btcMaxTarget
	target, err := compactTarget(0x207fffff)
	require.NoError(t, err)
	btcMaxTarget = target
	t.Cleanup(func() { btcMaxTarget = previous })
}

func requireContainsAll(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		require.Contains(t, text, part)
	}
}

// TestVerifyLogFixture verifies the golden log as a user would over time:
// a first run pins the first key on the tree of size 15 and checks its
// anchors (a Rekor entry, a calendar proof in a Bitcoin block from the
// offline headers file, two pending proofs) and every entry; a second run
// on the grown tree walks the key rotation without a pin, proves the tree
// consistent with the saved one, checks the new anchors with Rekor online
// and the Esplora sources (the bearer token goes to the gateway only); a
// third finds the tree unchanged.
func TestVerifyLogFixture(t *testing.T) {
	useEasyBitcoinTargets(t)
	h := newHarness(t)
	fx := h.fx
	h.n.view = fxSoloKey1

	first := h.verifyLog("--vkey", fx.key(0), "--anchors", "all", "--full")
	require.Equal(t, exitVerified, first.code, first.String())
	requireContainsAll(t, first.stdout,
		"fpverify verify-log: "+fx.Origin+", tree size 15, root "+fx.checkpoint(fxSoloKey1).RootHash,
		"info       trust: first run: pinned "+fx.key(0),
		"ok         checkpoint signature: signed by "+fx.key(0)+"; 1 keys entries applied",
		"ok         consistency: no saved checkpoint; the tree of size 15 is now trusted",
		"ok         rekor log: the genesis keys entry names the pinned Rekor log "+fx.TestOnly.RekorLogID,
		"ok         anchor 1 (rekor, checkpoint 7): Rekor entry ",
		"ok         anchor 2 (ots, checkpoint 7): in Bitcoin block 800000 ",
		"headers file",
		"pending    anchor 3 (ots, checkpoint 7): pending at https://cal-b.example.test",
		"pending    anchor 4 (ots, checkpoint 7): pending at https://cal-c.example.test",
		"info       anchors: the anchors of checkpoint 18 are newer than the verified tree",
		"ok         anchor coverage: no UTC day before the latest checkpoint's day 2027-01-15 is left to check",
		"ok         full scan: the 15 entries hash to the checkpoint's root",
		"ok         entry rules: every entry is canonical",
		"result: verified (exit 0)")
	info, err := os.Stat(h.state)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	st, err := loadTrustState(h.state)
	require.NoError(t, err)
	firstDay := fx.Anchors[0].ConfirmedAt / 86400 // Rekor's signed integration time of checkpoint 7's anchor
	assert.Equal(t, [5]int64{15, 15, 7, firstDay, 0},
		[5]int64{st.Checkpoint.Size, st.KeysThrough, st.LastAnchoredSize, st.LastAnchoredDay, int64(len(st.AnchorKeys) - 1)})
	assert.Equal(t, []keyRange{{Key: fx.key(0), FromLogIndex: -1, ToLogIndex: -1}}, st.LogKeys)

	// The grown tree: the rotation is vouched for by the dual-signed
	// checkpoint, the new anchors are checked online. The first checkpoint
	// after the anchored one is from the day the first run found anchored,
	// so every day stays covered across runs.
	h.n.view = fxLatest
	h.env["FP_TOKEN"] = "secret-token"
	second := h.verifyLog("--full", "--rekor-online", "--btc-source", fx.TestOnly.BTCSources[0], "--btc-source", fx.TestOnly.BTCSources[1],
		"--btc-headers", "", "--bearer-env", "FP_TOKEN", "--json", "--require-anchors")
	require.Equal(t, exitVerified, second.code, second.String())
	var rep report
	require.NoError(t, decodeJSON([]byte(second.stdout), &rep))
	assert.Equal(t, [3]any{resultVerified, int64(fxLatest), fx.checkpoint(fxLatest).RootHash}, [3]any{rep.Result, rep.TreeSize, rep.RootHash})
	lines := map[string]reportLine{}
	for _, l := range rep.Lines {
		lines[l.Check] = l
	}
	assert.Equal(t, reportLine{Status: statusOK, Check: "checkpoint signature", Detail: "signed by " + fx.key(1) + "; 2 keys entries applied"},
		lines["checkpoint signature"])
	assert.Equal(t, "the tree of size 19 extends the saved tree of size 15", lines["consistency"].Detail)
	assert.Equal(t, statusOK, lines["anchor 5 (rekor, checkpoint 18)"].Status)
	assert.Equal(t, reportLine{Status: statusOK, Check: "anchor 5 (rekor, checkpoint 18) online",
		Detail: "Rekor's tree of size 10 is consistent with the stored tree of size 7"}, lines["anchor 5 (rekor, checkpoint 18) online"])
	for _, id := range []int{6, 7, 8} {
		assert.Equal(t, statusPending, lines[fmt.Sprintf("anchor %d (ots, checkpoint 18)", id)].Status)
	}
	assert.Equal(t, reportLine{Status: statusOK, Check: "anchor coverage", Detail: "no UTC day before the latest checkpoint's day 2027-01-16 is left to check"},
		lines["anchor coverage"])
	assert.Equal(t, "the 19 entries hash to the checkpoint's root", lines["full scan"].Detail)
	assert.Equal(t, statusOK, lines["entry rules"].Status, lines["entry rules"].Detail)
	assert.NotContains(t, lines, "anchor 1 (rekor, checkpoint 7)", "--anchors new checks only anchors after the last anchored size")
	assert.Positive(t, h.n.authorized["log.example.test"])
	assert.Equal(t, []string{"log.example.test"}, slices.Collect(maps.Keys(h.n.authorized)), "the token goes to the gateway only")
	assert.NotContains(t, second.String(), "secret-token")
	st, err = loadTrustState(h.state)
	require.NoError(t, err)
	assert.Equal(t, [4]int64{19, 19, 18, fx.Anchors[4].ConfirmedAt / 86400}, [4]int64{st.Checkpoint.Size, st.KeysThrough, st.LastAnchoredSize, st.LastAnchoredDay})
	assert.Equal(t, []keyRange{{Key: fx.key(0), FromLogIndex: -1, ToLogIndex: 16}, {Key: fx.key(1), FromLogIndex: fxAddKey, ToLogIndex: -1}}, st.LogKeys)

	third := h.verifyLog()
	require.Equal(t, exitVerified, third.code, third.String())
	requireContainsAll(t, third.stdout, "ok         consistency: the tree of size 19 is unchanged", "signed by "+fx.key(1)+"; 0 keys entries applied")
}

// TestVerifyLogRejects runs verify-log on broken variants of the golden log
// and the expected failures (exit 1) and incomplete runs (exit 3), and on
// the few variants that must still pass.
func TestVerifyLogRejects(t *testing.T) {
	fx := loadFixture(t)
	k1, k2 := fx.batchID(t, fxFirstCommit), fx.batchID(t, fxSecondCommit)
	header, err := hex.DecodeString(fx.BTCHeaders["800000"])
	require.NoError(t, err)
	timeOf := func(index int64) int64 { return int64(fx.envelopeOf(t, index)["time"].(float64)) }
	suiteHash := fx.envelopeOf(t, 1)["body"].(map[string]any)["suite_hash"].(string)

	appendAudits := func(t *testing.T, h *harness, from int64, count int, edit func(body map[string]any)) {
		for i := range count {
			runID := 100 + i
			h.fx.appendEntry(t, from, fmt.Sprintf("run:%d", runID), func(body map[string]any) {
				body["run_id"] = runID
				edit(body)
			})
		}
		h.n.view = h.fx.addCheckpoint(t)
	}
	citeSecondBatch := func(body map[string]any) {
		body["batches"] = []any{map[string]any{"batch_id": k2, "commit_log_index": fxSecondCommit, "layer": "kbf"}}
	}
	// edited changes one entry and re-signs the log; the run checks every
	// entry.
	edited := func(index int64, edit func(body map[string]any)) func(t *testing.T, h *harness) []string {
		return func(t *testing.T, h *harness) []string {
			h.fx.editEntry(t, index, edit)
			h.fx.rebuild(t)
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}
	}
	// appended appends a copy of entry from with its body edited, and a
	// checkpoint; the run checks every entry.
	appended := func(from int64, subject string, edit func(body map[string]any)) func(t *testing.T, h *harness) []string {
		return func(t *testing.T, h *harness) []string {
			h.fx.appendEntry(t, from, subject, edit)
			h.n.view = h.fx.addCheckpoint(t)
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}
	}
	// withAnchors checks every anchor after setup.
	withAnchors := func(setup func(h *harness)) func(t *testing.T, h *harness) []string {
		return func(t *testing.T, h *harness) []string {
			setup(h)
			return []string{"--vkey", h.fx.key(0), "--anchors", "all"}
		}
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, h *harness) []string
		code  int
		want  string
		check func(t *testing.T, h *harness)
	}{
		// Trust: checkpoints, keys and consistency.
		{"fork", func(t *testing.T, h *harness) []string {
			h.pin(t, fxSoloKey1)
			h.fx.editEntry(t, fxAnnotation, func(body map[string]any) { body["note"] = "Another history" })
			h.fx.rebuild(t)
			return []string{"--anchors", "none"}
		}, exitFailed, "fork: two signed checkpoints of size 15 state different roots; both signed notes were written to ",
			func(t *testing.T, h *harness) {
				evidence, err := filepath.Glob(filepath.Join(filepath.Dir(h.state), "fpverify-fork-*.txt"))
				require.NoError(t, err)
				require.Len(t, evidence, 1)
				text, err := os.ReadFile(evidence[0])
				require.NoError(t, err)
				assert.Contains(t, string(text), h.fx.checkpoint(fxSoloKey1).SignedNote)
				st, err := loadTrustState(h.state)
				require.NoError(t, err)
				assert.NotEqual(t, h.fx.checkpoint(fxSoloKey1).RootHash, st.Checkpoint.Root, "a failed run keeps the saved checkpoint")
			}},
		{"rollback", func(t *testing.T, h *harness) []string {
			h.pin(t, fxLatest)
			h.n.view = 17
			return []string{"--anchors", "none"}
		}, exitFailed, "rollback: the latest checkpoint has size 17, smaller than the saved size 19", nil},
		{"bad signature", func(t *testing.T, h *harness) []string {
			c := h.fx.checkpoint(fxSoloKey1)
			text, sigLine, ok := strings.Cut(c.SignedNote, "\n\n")
			require.True(t, ok)
			fields := strings.Fields(sigLine)
			sig, err := base64.StdEncoding.DecodeString(fields[2])
			require.NoError(t, err)
			sig[len(sig)-1] ^= 1
			c.SignedNote = text + "\n\n" + fields[0] + " " + fields[1] + " " + base64.StdEncoding.EncodeToString(sig) + "\n"
			h.n.view = fxSoloKey1
			return []string{"--vkey", h.fx.key(0), "--anchors", "none"}
		}, exitFailed, "FAIL       log keys: the checkpoint of size 15 carries an invalid signature by " + fx.Origin + "\n", nil},
		{"checkpoint that states another size than its note", func(t *testing.T, h *harness) []string {
			c := *h.fx.checkpoint(fxSoloKey1)
			c.TreeSize = 14
			h.n.view, h.n.override["/checkpoint"] = fxSoloKey1, c
			return []string{"--vkey", h.fx.key(0), "--anchors", "none"}
		}, exitFailed, "FAIL       latest checkpoint: the checkpoint of size 14 states another size or root than its signed note", nil},
		{"tampered consistency proof", func(t *testing.T, h *harness) []string {
			h.pin(t, fxSoloKey1)
			for i, p := range h.fx.ConsistencyProofs {
				if p.OldSize == fxDualSigned && p.NewSize == fxLatest {
					h.fx.ConsistencyProofs[i].Hashes[0] = strings.Repeat("0", 64)
				}
			}
			h.n.view = fxLatest
			return []string{"--anchors", "none"}
		}, exitFailed, "the tree of size 19 is not consistent with the tree of size 16", nil},
		{"consistency proof of other sizes", func(t *testing.T, h *harness) []string {
			h.pin(t, fxSoloKey1)
			h.n.view, h.n.override["/proof/consistency?new=19&old=15"] = fxLatest, h.fx.consistencyProof(fxDualSigned, fxLatest)
			return []string{"--anchors", "none"}
		}, exitFailed, "FAIL       consistency: the server proved 16 → 19 instead of 15 → 19", nil},
		{"unknown pinned key", func(t *testing.T, h *harness) []string {
			_, vkey, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{9}, 32)), h.fx.Origin)
			require.NoError(t, err)
			h.n.view = fxSoloKey1
			return []string{"--vkey", vkey, "--anchors", "none"}
		}, exitFailed, "FAIL       log keys: " + errKeyChangeUnverified.Error(), nil},
		{"checkpoint signed by an unknown key", func(t *testing.T, h *harness) []string {
			h.pin(t, fxLatest)
			h.fx.signWithUnknownKey(t, h.fx.checkpoint(fxLatest))
			return []string{"--anchors", "none"}
		}, exitFailed, "the checkpoint of size 19 is not signed by a trusted log key", nil},
		{"key of another origin", func(t *testing.T, h *harness) []string {
			_, vkey, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{9}, 32)), "other.example.test/fingerprint-log")
			require.NoError(t, err)
			return []string{"--vkey", vkey}
		}, exitFailed, "the pinned key names other.example.test/fingerprint-log, but the log's origin is " + fx.Origin, nil},
		{"rotation without a checkpoint of the old key", func(t *testing.T, h *harness) []string {
			h.pin(t, fxSoloKey1)
			h.n.view, h.n.hidden[fxDualSigned] = fxLatest, true
			return []string{"--anchors", "none"}
		}, exitFailed, errKeyChangeUnverified.Error(), func(t *testing.T, h *harness) {
			st, err := loadTrustState(h.state)
			require.NoError(t, err)
			assert.Equal(t, int64(fxSoloKey1), st.Checkpoint.Size, "nothing is saved")
		}},
		// After a rotation no old key vouched for, a first run trusts the
		// key pinned out of band, and only that one.
		{"rotation without a checkpoint of the old key, new key pinned", func(t *testing.T, h *harness) []string {
			h.n.hidden[fxDualSigned] = true
			return []string{"--vkey", h.fx.key(1), "--anchors", "none", "--full"}
		}, exitVerified, "ok         checkpoint signature: signed by " + fx.key(1) + "; 3 keys entries applied", nil},
		{"rotation without a checkpoint of the old key, old key pinned", func(t *testing.T, h *harness) []string {
			h.n.hidden[fxDualSigned] = true
			return []string{"--vkey", h.fx.key(0), "--anchors", "none"}
		}, exitFailed, "FAIL       log keys: " + errKeyChangeUnverified.Error() + "\n", nil},
		{"entries page that does not advance", func(t *testing.T, h *harness) []string {
			h.n.override["/entries?from=0&to=19&type=keys"] = entriesPage{Entries: []entryView{}, NextFrom: 0, TreeSize: fxLatest}
			return []string{"--vkey", h.fx.key(0), "--anchors", "none"}
		}, exitIncomplete, "incomplete log keys: the entries page [0, 19) continues at 0", nil},
		{"gateway down", func(t *testing.T, h *harness) []string {
			h.n.view = 99
			return []string{"--vkey", h.fx.key(0)}
		}, exitIncomplete, "incomplete latest checkpoint", nil},

		// Entries under --full.
		{"non-canonical entry", func(t *testing.T, h *harness) []string {
			e := &h.fx.Entries[fxAnnotation]
			e.CanonicalJSON = strings.Replace(e.CanonicalJSON, `{"body":`, `{ "body":`, 1)
			h.fx.rebuild(t)
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "entry 14 is not canonical JSON", nil},
		{"wrong leaf hash", func(t *testing.T, h *harness) []string {
			h.fx.Entries[fxAnnotation].LeafHash = strings.Repeat("0", 64)
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "entry 14: the served leaf hash 0000", nil},
		{"member name equal to a field name up to case", func(t *testing.T, h *harness) []string {
			// "\u212aind" (Kelvin sign) is "kind" to a case-folding reader:
			// three e2e uses of k2 would read as channel audits.
			appendAudits(t, h, fxE2EAudit, 3, func(body map[string]any) {
				citeSecondBatch(body)
				delete(body, "kind")
				body["\u212aind"] = "channel"
			})
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "entry 19: the audit body does not decode: the member \"\u212aind\" is not \"kind\": the names differ in case only", nil},
		{"entry time before its predecessor's", func(t *testing.T, h *harness) []string {
			h.fx.editEnvelope(t, fxAnnotation, func(env map[string]any) { env["time"] = timeOf(fxDrift) - 1 })
			h.fx.rebuild(t)
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, fmt.Sprintf("entry 14 has time %d, before the previous entry's %d", timeOf(fxDrift)-1, timeOf(fxDrift)), nil},
		{"method definition changed", edited(1, func(body map[string]any) { body["definition"].(map[string]any)["version"] = "v1-changed" }),
			exitFailed, "method entry 1: suite hash " + suiteHash + " is not SHA-256 of the definition", nil},
		{"confirm audit of a non-audit", edited(fxConfirmAudit, func(body map[string]any) { body["confirm_of_log_index"] = 3 }),
			exitFailed, "entry 9 cites confirmed audit entry 3, which is a eval entry, not audit", nil},
		{"state change citing a later entry", edited(fxStateChange, func(body map[string]any) { body["audit_log_indexes"] = []any{8, 12} }),
			exitFailed, "entry 11 cites audit entry 12, which is not an earlier entry", nil},
		// A model audited every N days states its state window.
		{"state change with its window", appended(fxStateChange, "state:e2e", func(body map[string]any) { body["window_days"] = 16 }),
			exitVerified, "ok         entry rules: every entry is canonical", nil},
		{"state change with a window of no days", appended(fxStateChange, "state:e2e", func(body map[string]any) { body["window_days"] = 0 }),
			exitFailed, "entry 19: the state_change window_days 0 is not a positive number of days", nil},
		{"drift citing a non-baseline", edited(fxDrift, func(body map[string]any) { body["baseline_log_index"] = 3 }),
			exitFailed, "entry 13 cites baseline entry 3, which is a eval entry, not baseline", nil},
		{"annotation of a later entry", edited(fxAnnotation, func(body map[string]any) { body["target_log_index"] = 15 }),
			exitFailed, "annotation entry 14 is about entry 15, which is not an earlier entry", nil},
		{"anchor entry with another submission time", edited(fxFirstAnchor, func(body map[string]any) {
			ots := body["ots"].([]any)[0].(map[string]any)
			ots["submitted_at"] = ots["submitted_at"].(float64) + 1
		}), exitFailed, "anchor entry 7 states an OpenTimestamps submission to https://cal-a.example.test that the log's anchors do not hold", nil},
		{"keys entry left out of the keys listing", func(t *testing.T, h *harness) []string {
			h.fx.appendEntry(t, fxRetireKey, "keys:retire_log_key", func(map[string]any) {})
			h.n.view = h.fx.addCheckpoint(t)
			h.n.override["/entries?from=0&to=20&type=keys"] = h.fx.keysListing(h.n.view, 0, fxAddKey, fxRetireKey)
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "keys entry 19 was left out of the keys listing", nil},
		{"second genesis left out of an earlier run's keys listing", func(t *testing.T, h *harness) []string {
			h.fx.appendEntry(t, 0, "keys:genesis", func(body map[string]any) { body["log_verifier_keys"] = []any{h.fx.key(1)} })
			h.n.view = h.fx.addCheckpoint(t)
			h.n.override["/entries?from=0&to=20&type=keys"] = h.fx.keysListing(h.n.view, 0, fxAddKey, fxRetireKey)
			r := h.verifyLog("--vkey", h.fx.key(0), "--anchors", "none")
			require.Equal(t, exitVerified, r.code, r.String())
			return []string{"--anchors", "none", "--full"}
		}, exitFailed, `keys entry 19 records the change "genesis"; only entry 0 is the genesis`, nil},
		{"batch committed twice", appended(fxFirstCommit, "batch:"+k1, func(map[string]any) {}),
			exitFailed, "batch " + k1 + " is committed twice (entry 19)", nil},
		{"audit of a batch in another layer", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxE2EAudit, 1, func(body map[string]any) {
				citeSecondBatch(body)
				body["batches"].([]any)[0].(map[string]any)["layer"] = "fc"
			})
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "audit entry 19 cites batch " + k2 + " (fc) at entry 6, which commits batch " + k2 + " (kbf)", nil},
		{"e2e audit of a revealed batch", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxE2EAudit, 1, func(map[string]any) {})
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "audit entry 19 (e2e) cites batch ", nil},
		{"channel audit of a revealed batch", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxChannelAudit, 1, func(map[string]any) {})
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "audit entry 19 (channel) cites batch ", nil},
		{"more uses than committed", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxE2EAudit, 3, citeSecondBatch)
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "was used by 3 e2e and confirm audits [19 20 21], more than its max_uses 2", nil},
		{"channel audits are not counted", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxChannelAudit, 3, citeSecondBatch)
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitVerified, "ok         entry rules: every entry is canonical", nil},
		{"lab run", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxE2EAudit, 1, func(body map[string]any) { body["network_policy"], body["batches"] = "lab", []any{} })
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "audit entry 19 is a lab run", nil},
		{"aborted run", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxE2EAudit, 1, func(body map[string]any) { body["result"], body["batches"] = "ABORTED", []any{} })
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "audit entry 19 has the result ABORTED", nil},
		{"negative fillers", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxE2EAudit, 1, func(body map[string]any) { body["fillers"], body["batches"] = -1, []any{} })
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "audit entry 19 states -1 fillers", nil},
		{"fillers stated", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxE2EAudit, 1, func(body map[string]any) { body["fillers"], body["batches"] = 76, []any{} })
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitVerified, "ok         entry rules: every entry is canonical", nil},
		{"evaluation interval", appended(3, "baseline:1", func(body map[string]any) { body["ci_hi"] = body["ci_hi"].(float64) + 0.001 }),
			exitFailed, "eval entry 19 states the interval", nil},
		{"evaluation p-values out of order", appended(3, "baseline:1", func(body map[string]any) { body["p_values"] = []any{0.5, 0.2, 0.01} }),
			exitFailed, "eval entry 19: the p-values are not in ascending order", nil},
		{"more evaluation p-values than runs", appended(4, "baseline:1", func(body map[string]any) {
			values := make([]any, 101)
			for i := range values {
				values[i] = float64(i) / 1000
			}
			body["p_values"] = values
		}), exitFailed, "eval entry 19 has 101 p-values for 100 runs", nil},

		// Anchors.
		{"anchored digest", withAnchors(func(h *harness) { h.fx.Anchors[0].Digest = strings.Repeat("0", 64) }),
			exitFailed, "anchor 1 (rekor, checkpoint 7): the anchored digest 0000", nil},
		{"anchored checkpoint signed by an unknown key", func(t *testing.T, h *harness) []string {
			h.fx.signWithUnknownKey(t, h.fx.checkpoint(fxFirstAnchor))
			return []string{"--vkey", h.fx.key(0), "--anchors", "all"}
		}, exitFailed, "FAIL       anchored checkpoint 7: the checkpoint of size 7 is not signed by a trusted log key", nil},
		{"anchored checkpoint served for another size", withAnchors(func(h *harness) { h.n.override["/checkpoints/7"] = *h.fx.checkpoint(fxSoloKey1) }),
			exitFailed, "FAIL       anchored checkpoint 7: the server returned checkpoint 15 of " + fx.Origin + " for checkpoint 7", nil},
		{"Rekor log other than the pinned one", func(t *testing.T, h *harness) []string {
			return []string{"--vkey", h.fx.key(0), "--rekor-log-id", productionRekorLogID}
		}, exitFailed, "this log is not anchored to the pinned Rekor instance", nil},
		{"stored raw Rekor reply without the entry", withAnchors(func(h *harness) {
			var receipt map[string]any
			require.NoError(t, decodeJSON(h.fx.Anchors[0].Receipt, &receipt))
			receipt["raw_response_b64"] = base64.StdEncoding.EncodeToString([]byte(`{}`))
			text, err := encodeJSON(receipt)
			require.NoError(t, err)
			h.fx.Anchors[0].Receipt = text
		}), exitFailed, "FAIL       anchor 1 (rekor, checkpoint 7): the stored raw Rekor reply does not hold the receipt's entry", nil},
		// The online check asks the Rekor instance of the genesis keys
		// entry, never the host an anchor is listed with (the fake network
		// has no route to it).
		{"Rekor anchors listed at another host", func(t *testing.T, h *harness) []string {
			for i := range h.fx.Anchors {
				if h.fx.Anchors[i].Kind == anchorKindRekor {
					h.fx.Anchors[i].Target = "https://attacker.example.test"
				}
			}
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--rekor-online"}
		}, exitVerified, "ok         anchor 1 (rekor, checkpoint 7) online: ", nil},
		{"Rekor inconsistent online", func(t *testing.T, h *harness) []string {
			for i := range h.fx.RekorOnline {
				h.fx.RekorOnline[i].Proof.Hashes[0] = strings.Repeat("0", 64)
			}
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--rekor-online"}
		}, exitFailed, "Rekor's tree of size 10 is not consistent with the stored tree of size 7", nil},
		{"proof pending for more than 48 hours", func(t *testing.T, h *harness) []string {
			h.now = h.fx.TestOnly.ExportedAt + 17*3600
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--require-ots"}
		}, exitFailed, "FAIL       anchor 3 (ots, checkpoint 7): still unconfirmed 49h0m0s after its submission to https://cal-b.example.test (listed as pending)", nil},
		{"proof given up for more than 48 hours", func(t *testing.T, h *harness) []string {
			h.now = h.fx.TestOnly.ExportedAt + 17*3600
			h.fx.Anchors[2].Status = anchorFailed
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--require-ots"}
		}, exitFailed, "FAIL       anchor 3 (ots, checkpoint 7): still unconfirmed 49h0m0s after its submission to https://cal-b.example.test (listed as failed)", nil},
		{"proof given up, not required", withAnchors(func(h *harness) { h.fx.Anchors[2].Status = anchorFailed }),
			exitVerified, "warn       anchor 3 (ots, checkpoint 7): given up unconfirmed by the log; the proof is pending at https://cal-b.example.test", nil},
		{"proof listed as confirmed without a Bitcoin attestation", withAnchors(func(h *harness) { h.fx.Anchors[2].Status = anchorConfirmed }),
			exitFailed, "FAIL       anchor 3 (ots, checkpoint 7): listed as confirmed, but the proof holds no Bitcoin attestation", nil},
		{"a day without an anchor", func(t *testing.T, h *harness) []string {
			h.fx.Anchors = slices.DeleteFunc(h.fx.Anchors, func(a anchorView) bool { return a.CheckpointSize == 7 })
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--require-anchors"}
		}, exitFailed, "FAIL       anchor coverage: no verified anchor on 2027-01-15", nil},
		{"a day without an anchor, not required", withAnchors(func(h *harness) {
			h.fx.Anchors = slices.DeleteFunc(h.fx.Anchors, func(a anchorView) bool { return a.CheckpointSize == 7 })
		}), exitVerified, "warn       anchor coverage: no verified anchor on 2027-01-15", nil},
		{"header sources disagree", func(t *testing.T, h *harness) []string {
			for height, text := range h.n.headers["btc-b.example.test"] {
				raw, err := hex.DecodeString(text)
				require.NoError(t, err)
				raw[68]++ // the block time
				h.n.headers["btc-b.example.test"][height] = hex.EncodeToString(raw)
			}
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--btc-headers", "",
				"--btc-source", h.fx.TestOnly.BTCSources[0], "--btc-source", h.fx.TestOnly.BTCSources[1]}
		}, exitFailed, "the header sources disagree on the block at height 800000", nil},
		{"header sources serve another block hash", func(t *testing.T, h *harness) []string {
			h.n.blockHashes["800000"] = strings.Repeat("ab", 32)
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--btc-headers", "",
				"--btc-source", h.fx.TestOnly.BTCSources[0], "--btc-source", h.fx.TestOnly.BTCSources[1]}
		}, exitFailed, "FAIL       anchor 2 (ots, checkpoint 7): the Bitcoin attestation at height 800000: the header hashes to block " + blockHash(header) +
			", not " + strings.Repeat("ab", 32), nil},
		{"one header source", func(t *testing.T, h *harness) []string {
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--btc-headers", "", "--btc-source", h.fx.TestOnly.BTCSources[0]}
		}, exitIncomplete, "fewer than two header sources on distinct hosts answered for height 800000", nil},
		{"header that does not meet its target", func(t *testing.T, h *harness) []string {
			for height, text := range h.fx.BTCHeaders {
				raw, err := hex.DecodeString(text)
				require.NoError(t, err)
				binary.LittleEndian.PutUint32(raw[72:76], 0x1d00ffff) // the mainnet genesis target
				h.fx.BTCHeaders[height] = hex.EncodeToString(raw)
			}
			h.writeHeaders(t)
			return []string{"--vkey", h.fx.key(0), "--anchors", "all"}
		}, exitFailed, "does not meet its target", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			useEasyBitcoinTargets(t)
			h := newHarness(t)
			args := c.setup(t, h)
			r := h.verifyLog(args...)
			assert.Equal(t, c.code, r.code, r.String())
			assert.Contains(t, r.stdout, c.want)
			if c.check != nil {
				c.check(t, h)
			}
		})
	}

	// Headers whose target is above the proof-of-work floor are refused.
	t.Run("proof-of-work floor", func(t *testing.T) {
		h := newHarness(t)
		r := h.verifyLog("--vkey", h.fx.key(0), "--anchors", "all")
		assert.Equal(t, exitFailed, r.code, r.String())
		assert.Contains(t, r.stdout, "claims a target above the proof-of-work floor")
	})
}

// TestVerifyEntryAndBatchFixture verifies single entries (with and without
// what they cite) and the revealed batch: its items hash to the committed
// root, its usage counts the e2e and confirm audits but lists the channel
// audit. A commit served for another batch id, a reveal that differs from
// its commit, an audit after the reveal, an entry or proof served for
// another index and an evaluation that breaks its own rules fail.
func TestVerifyEntryAndBatchFixture(t *testing.T) {
	h := newHarness(t)
	fx := h.fx
	entry := func(index int64, extra ...string) runResult {
		return h.run(append([]string{"verify-entry", strconv.FormatInt(index, 10), "--base-url", testBaseURL, "--state", h.state}, extra...)...)
	}
	r := entry(fxE2EAudit, "--vkey", fx.key(0), "--deep")
	require.Equal(t, exitVerified, r.code, r.String())
	requireContainsAll(t, r.stdout, "ok         entry 8: a canonical audit entry with leaf hash "+fx.Entries[fxE2EAudit].LeafHash+", included in the tree of size 19",
		"ok         entry 8 rules: the entry and every entry it cites check out", "entry: "+fx.Entries[fxE2EAudit].CanonicalJSON)
	for _, index := range []int64{1, 3, 11, 13, fxConfirmAudit, fxChannelAudit, fxReveal} {
		r = entry(index, "--deep")
		assert.Equal(t, exitVerified, r.code, r.String())
		assert.Contains(t, r.stdout, fmt.Sprintf("entry %d rules: the entry and every entry it cites check out", index))
	}
	r = entry(fxE2EAudit)
	assert.Equal(t, exitVerified, r.code, r.String())
	assert.Contains(t, r.stdout, "the entry's own rules check out (--deep also checks what it cites)")
	r = entry(25)
	assert.Equal(t, exitIncomplete, r.code, r.String())
	assert.Contains(t, r.stdout, "entry 25 is not covered by the latest checkpoint (size 19)")

	batch := func(id string, extra ...string) runResult {
		return h.run(append([]string{"verify-batch", id, "--base-url", testBaseURL, "--state", h.state}, extra...)...)
	}
	k1 := fx.batchID(t, fxFirstCommit)
	out := filepath.Join(h.dir, "k1.json")
	r = batch(k1, "--check-usage", "--out", out)
	require.Equal(t, exitVerified, r.code, r.String())
	requireContainsAll(t, r.stdout, "ok         batch commit: batch "+k1+" committed in entry 5",
		"ok         batch root: the 3 items revealed in entry 17 hash to the committed root",
		"ok         batch usage: 2 of max 2 uses by e2e and confirm audits [8 9]; channel audits [10] not counted")
	written, err := os.ReadFile(out)
	require.NoError(t, err)
	var reveal struct {
		Body struct {
			Content rawJSON `json:"content"`
		} `json:"body"`
	}
	require.NoError(t, decodeJSON([]byte(fx.Entries[fxReveal].CanonicalJSON), &reveal))
	assert.Equal(t, string(reveal.Body.Content), string(written))
	r = batch(fx.batchID(t, fxSecondCommit))
	assert.Equal(t, exitIncomplete, r.code, r.String())
	assert.Contains(t, r.stdout, "is not revealed in the tree of size 19 yet")

	// Broken variants: each fails (exit 1).
	revealItem := func(body map[string]any) map[string]any {
		return body["content"].(map[string]any)["items"].([]any)[0].(map[string]any)
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, h *harness) []string
		want  string
	}{
		// The subject is the server's index: a commit served for another
		// batch id is refused.
		{"commit served for another batch", func(t *testing.T, h *harness) []string {
			h.fx.Subjects[fxFirstCommit], h.fx.Subjects[fxReveal] = "batch:kbf_attacker_chosen", "batch:kbf_attacker_chosen"
			return []string{"verify-batch", "kbf_attacker_chosen"}
		}, "FAIL       batch commit: entry 5, served for batch:kbf_attacker_chosen, commits batch " + k1},
		{"revealed layer", func(t *testing.T, h *harness) []string {
			h.fx.editEntry(t, fxReveal, func(body map[string]any) { body["content"].(map[string]any)["layer"] = "fc" })
			h.fx.rebuild(t)
			return []string{"verify-batch", k1}
		}, "FAIL       batch root: batch " + k1 + ": the revealed layer fc is not the committed layer kbf"},
		{"committed item count", func(t *testing.T, h *harness) []string {
			h.fx.editEntry(t, fxFirstCommit, func(body map[string]any) { body["item_count"] = 2 })
			h.fx.rebuild(t)
			return []string{"verify-batch", k1}
		}, "FAIL       batch root: batch " + k1 + ": 3 items revealed, 2 committed"},
		// One changed item byte: the reveal no longer matches its commitment.
		{"changed item", func(t *testing.T, h *harness) []string {
			h.fx.editEntry(t, fxReveal, func(body map[string]any) {
				item := revealItem(body)
				for _, key := range slices.Sorted(maps.Keys(item)) {
					if s, ok := item[key].(string); ok {
						item[key] = s + "x"
						return
					}
				}
				t.Fatal("the item has no string field")
			})
			h.fx.rebuild(t)
			return []string{"verify-batch", k1}
		}, "FAIL       batch root: batch " + k1 + ": the revealed items hash to "},
		{"audit after the reveal", func(t *testing.T, h *harness) []string {
			h.fx.appendEntry(t, fxChannelAudit, "run:100", func(body map[string]any) { body["run_id"] = 100 })
			h.n.view = h.fx.addCheckpoint(t)
			return []string{"verify-batch", k1, "--check-usage"}
		}, "FAIL       batch usage: audit entry 19 cites the batch outside its commit (5) and reveal (17)"},
		{"another entry served", func(t *testing.T, h *harness) []string {
			h.n.override["/entries/8"] = h.fx.Entries[fxConfirmAudit]
			return []string{"verify-entry", "8"}
		}, "FAIL       entry 8: the server returned entry 9 for entry 8"},
		{"inclusion proof of another entry", func(t *testing.T, h *harness) []string {
			h.n.override["/proof/inclusion?index=8&size=19"] = h.fx.inclusionProof(fxConfirmAudit, fxLatest)
			return []string{"verify-entry", "8"}
		}, "FAIL       entry 8: the server proved entry 9 in the tree of size 19 instead of entry 8 in size 19"},
		// verify-entry without --deep still checks an evaluation's own rules.
		{"end-to-end evaluation outside the lab", func(t *testing.T, h *harness) []string {
			h.fx.appendEntry(t, 3, "baseline:1", func(body map[string]any) {
				body["source"], body["environment"] = "e2e_evaluation", "production"
			})
			h.n.view = h.fx.addCheckpoint(t)
			return []string{"verify-entry", "19"}
		}, `FAIL       entry 19 rules: eval entry 19 is an end-to-end evaluation in the "production" environment, not lab`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			args := append(c.setup(t, h), "--base-url", testBaseURL, "--state", h.state, "--vkey", h.fx.key(0))
			r := h.run(args...)
			assert.Equal(t, exitFailed, r.code, r.String())
			assert.Contains(t, r.stdout, c.want)
		})
	}
}

// bundleFixture is a bundle of testdata decoded for edits.
func bundleFixture(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	var b map[string]any
	require.NoError(t, decodeJSON(data, &b))
	return b
}

// fileSHA256 is the hex SHA-256 of a file.
func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// writeBundle writes the canonical JSON of an edited bundle, as an exporter
// would, and points the eval entries [from, from+5) of the golden log at
// it; the caller rebuilds the log. It returns the file and its SHA-256.
func (h *harness) writeBundle(t *testing.T, bundle map[string]any, from int64) (string, string) {
	t.Helper()
	data, err := canonicalJSON(bundle)
	require.NoError(t, err)
	return h.writeBundleData(t, data, from)
}

// writeBundleData is writeBundle for a bundle file given byte for byte.
func (h *harness) writeBundleData(t *testing.T, data []byte, from int64) (string, string) {
	t.Helper()
	path := filepath.Join(h.dir, "bundle.json")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	for index := from; index < from+5; index++ {
		h.fx.editEntry(t, index, func(body map[string]any) { body["data_sha256"] = sha })
		h.fx.Subjects[index] = evalBundleSubjectPrefix + sha
	}
	return path, sha
}

// setInterval sets the counts of an eval entry or a bundle summary and
// the 95 % Clopper–Pearson interval they give.
func setInterval(t *testing.T, summary map[string]any, detections, n int) {
	t.Helper()
	lo, hi, ok := clopperPearson95(detections, n)
	require.True(t, ok)
	summary["detections"], summary["n"], summary["ci_lo"], summary["ci_hi"] = detections, n, lo, hi
}

// TestVerifyEvalFixture verifies the end-to-end evaluation entries of the
// golden log against the two lab evidence bundles the service exported and
// imported (TestTransparencyLogGoldenFixture): a bundle of this log, whose
// source checkpoint is tied to the verified tree, and one of another log,
// whose trust is reported as the importer's statement; with --all every
// key is logged once. Each variant then changes the bundle (re-hashed, with
// its entries pointed at it, as a forger would) or an entry, and fails: a
// changed byte, a form that is not canonical, an unknown or missing member,
// a recount, a run before the method or before its batch commit, a broken
// inclusion proof, a criterion the method does not state, a source key the
// log did not trust, a source tree the log does not extend, an entry that
// misstates the bundle or drops its baseline, and a key logged twice. The
// criterion and key grammars are checked on their own.
func TestVerifyEvalFixture(t *testing.T) {
	h := newHarnessAt(t, fxEvalLatest)
	fx := h.fx
	same, cross := filepath.Join("testdata", sameOriginBundle), filepath.Join("testdata", crossOriginBundle)
	sameSHA, crossSHA := fileSHA256(t, same), fileSHA256(t, cross)
	sameSource := bundleFixture(t, sameOriginBundle)["source"].(map[string]any)
	require.Equal(t, fx.key(1), sameSource["vkey"], "this log's bundle is signed by the log's second key")
	require.Equal(t, fx.checkpoint(fxEvalSource).SignedNote, sameSource["checkpoint"], "this log's bundle carries its stored checkpoint")
	for index := int64(fxSameOriginEval); index < fxEvalLatest; index++ {
		want := sameSHA
		if index >= fxCrossOriginEval {
			want = crossSHA
		}
		require.Equal(t, evalBundleSubjectPrefix+want, fx.Subjects[index], "entry %d", index)
	}
	evalRun := func(h *harness, index int64, bundle string, extra ...string) runResult {
		return h.run(append([]string{"verify-eval", strconv.FormatInt(index, 10), "--bundle", bundle, "--base-url", testBaseURL, "--state", h.state}, extra...)...)
	}

	// The whole log, its evaluation entries' own rules included, verifies.
	r := h.verifyLog("--vkey", fx.key(0), "--anchors", "none", "--full")
	require.Equal(t, exitVerified, r.code, r.String())
	r = h.run("verify-entry", "22", "--deep", "--base-url", testBaseURL, "--state", h.state)
	require.Equal(t, exitVerified, r.code, r.String())
	assert.Contains(t, r.stdout, "ok         entry 22 rules: the entry and every entry it cites check out")

	r = evalRun(h, fxSameOriginEval, same)
	require.Equal(t, exitVerified, r.code, r.String())
	requireContainsAll(t, r.stdout,
		"ok         entry 21: a canonical eval entry with leaf hash "+fx.Entries[fxSameOriginEval].LeafHash+", included in the tree of size 31",
		"ok         bundle file: "+sameSHA+", the bundle entry 21 names: fp-eval-bundle/v2 of model-a under method v2 (entry 19 of "+fx.Origin+
			"), 5 runs that sent probes and 1 that sent none, 5 keys; its 4 source entries are in the signed tree of size 21",
		"ok         source log: this log: the source checkpoint of size 21 is signed by a log key trusted at that size and the verified tree of size 31 extends it",
		"ok         entry 21 against the bundle: logs key honest (result:REJECT): 0 detections in 3 runs, 1 aborted, as the bundle's recount",
		"entry: "+fx.Entries[fxSameOriginEval].CanonicalJSON)
	assert.NotContains(t, r.stdout, "bundle entries")

	// Counting rule v2: honest/kbf counts the runs with a valid KBF layer,
	// honest/l1 none (the lab runs carry no L1 layer).
	r = evalRun(h, 23, same, "--all")
	require.Equal(t, exitVerified, r.code, r.String())
	requireContainsAll(t, r.stdout,
		"ok         entry 23 against the bundle: logs key honest/l1 (flag:l1_mismatch|flag:l1_mixed_routing): 0 detections in 0 runs, 1 aborted",
		"ok         entry 22 against the bundle: logs key honest/kbf (layer_p<=kbf:0.05): 1 detections in 2 runs, 1 aborted",
		"ok         entry 24 against the bundle: logs key probe_aware (result:REJECT): 0 detections in 0 runs, 0 aborted",
		"ok         entry 25 against the bundle: logs key substitute_downgrade (result:REJECT|hard:L0_mismatch): 1 detections in 1 runs, 0 aborted",
		"ok         bundle entries: the 5 entries [21 22 23 24 25] listed for bundle:"+sameSHA+" log each of the bundle's 5 keys once")

	// A bundle of another log: its runs cite that log, the entries cite the
	// equal method here; the trust in that log's key is reported.
	labKey := bundleFixture(t, crossOriginBundle)["source"].(map[string]any)["vkey"].(string)
	r = evalRun(h, fxCrossOriginEval, cross, "--all", "--json")
	require.Equal(t, exitVerified, r.code, r.String())
	var rep report
	require.NoError(t, decodeJSON([]byte(r.stdout), &rep))
	assert.Equal(t, resultVerified, rep.Result)
	assert.Contains(t, rep.Lines, reportLine{Status: statusWarn, Check: "source log",
		Detail: "source log lab.example.test/fingerprint-log, key " + labKey + ": trust is the importing operator's statement; verify that log with verify-log"})
	assert.Contains(t, rep.Lines, reportLine{Status: statusOK, Check: "bundle entries",
		Detail: "the 5 entries [26 27 28 29 30] listed for bundle:" + crossSHA + " log each of the bundle's 5 keys once"})

	// Entries that are not end-to-end evaluations, or not in the tree yet.
	r = evalRun(h, 3, same)
	assert.Equal(t, exitFailed, r.code, r.String())
	assert.Contains(t, r.stdout, "FAIL       entry 3: eval entry 3 is a calibration evaluation, not an end-to-end evaluation with a bundle")
	r = evalRun(h, 2, same)
	assert.Equal(t, exitFailed, r.code, r.String())
	assert.Contains(t, r.stdout, "FAIL       entry 2: entry 2 is a baseline entry, not an eval entry")
	r = evalRun(h, 35, same)
	assert.Equal(t, exitIncomplete, r.code, r.String())
	assert.Contains(t, r.stdout, "entry 35 is not covered by the latest checkpoint (size 31)")

	cases := []struct {
		name  string
		setup func(t *testing.T, h *harness) (index int64, bundle string, extra []string)
		want  string
	}{
		{"one changed byte", func(t *testing.T, h *harness) (int64, string, []string) {
			data, err := os.ReadFile(same)
			require.NoError(t, err)
			changed := bytes.Replace(data, []byte(`"created_at":1800116460`), []byte(`"created_at":1800116461`), 1)
			require.NotEqual(t, data, changed)
			path := filepath.Join(h.dir, "bundle.json")
			require.NoError(t, os.WriteFile(path, changed, 0o600))
			return fxSameOriginEval, path, nil
		}, "FAIL       bundle file: entry 21 names the bundle " + sameSHA + "; the file's SHA-256 is "},
		// The same bundle, indented: its entries name this file, which is
		// not the bundle's one byte form.
		{"not canonical JSON", func(t *testing.T, h *harness) (int64, string, []string) {
			data, err := encodeJSONIndent(bundleFixture(t, sameOriginBundle))
			require.NoError(t, err)
			path, _ := h.writeBundleData(t, data, fxSameOriginEval)
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, "FAIL       bundle file: the bundle is not canonical JSON"},
		{"unknown member in a run", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			b["runs"].([]any)[0].(map[string]any)["audit"].(map[string]any)["operator_note"] = "x"
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, `FAIL       bundle file: the bundle does not decode as fp-eval-bundle/v2: json: unknown field "operator_note"`},
		{"missing member", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			delete(b["runs"].([]any)[0].(map[string]any)["audit"].(map[string]any), "seed")
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, "FAIL       bundle file: the bundle is not in the fp-eval-bundle/v2 form"},
		// The forger changes a summary, its entry and the hashes
		// consistently: the recount of the runs still differs.
		{"recount", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			setInterval(t, b["scenarios"].([]any)[1].(map[string]any), 0, 2)
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.editEntry(t, 22, func(body map[string]any) { setInterval(t, body, 0, 2) })
			h.fx.rebuild(t)
			return 22, path, nil
		}, "FAIL       bundle file: summaries: key honest/kbf states 0 detections in 2 runs; the runs give 1 in 2"},
		// The forger counts a run without a valid KBF layer under
		// honest/kbf, consistently with its counts: counting rule v2 lists
		// it as not applicable.
		{"v2 not_applicable counting differs", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			kbf := b["scenarios"].([]any)[1].(map[string]any)
			require.Equal(t, "honest/kbf", kbf["key"])
			na := kbf["not_applicable_run_ids"].([]any)
			require.Len(t, na, 1)
			kbf["run_ids"] = append(kbf["run_ids"].([]any), na[0])
			kbf["not_applicable_run_ids"] = []any{}
			setInterval(t, kbf, 1, 3)
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.editEntry(t, 22, func(body map[string]any) {
				setInterval(t, body, 1, 3)
				delete(body, "not_applicable")
			})
			h.fx.rebuild(t)
			return 22, path, nil
		}, "FAIL       bundle file: summaries: key honest/kbf states 1 detections in 3 runs; the runs give 1 in 2"},
		{"fillers outside probe_aware", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			b["runs"].([]any)[0].(map[string]any)["audit"].(map[string]any)["fillers"] = 3
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, `FAIL       bundle file: runs: run 5: the run of scenario "honest" sent 3 fillers; only probe_aware runs send fillers, and they always do`},
		{"probe_aware without fillers", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			b["runs"].([]any)[0].(map[string]any)["scenario"] = "probe_aware"
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, `FAIL       bundle file: runs: run 5: the run of scenario "probe_aware" sent 0 fillers; only probe_aware runs send fillers, and they always do`},
		{"manifest hash mismatch", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			b["manifest"] = `{"planned_runs":56,"schema":"fp-eval-manifest/v1"}`
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, "FAIL       bundle file: manifest: no embedded annotation of method entry 19 registers the manifest"},
		{"manifest registered after a run started", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			a := b["runs"].([]any)[0].(map[string]any)["audit"].(map[string]any)
			a["started_at"] = float64(h.fx.Entries[fxEvalManifest].CreatedAt - 1)
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, "FAIL       bundle file: manifest: annotation 20 registers the manifest at " + utc(h.fx.Entries[fxEvalManifest].CreatedAt) + ", after run 5 started at"},
		{"run started before the method was logged", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			b["runs"].([]any)[0].(map[string]any)["audit"].(map[string]any)["started_at"] = h.fx.Entries[fxEvalMethod].CreatedAt - 60
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, "FAIL       bundle file: runs: run 5: the run started at " + utc(h.fx.Entries[fxEvalMethod].CreatedAt-60) +
			", before method v2 was logged at " + utc(h.fx.Entries[fxEvalMethod].CreatedAt)},
		// In the other log, method v1 is logged at 16:22:00 and the run's
		// KBF batch committed at 16:23:00; the run, started at 16:25:00,
		// moves to 16:22:40, between the two.
		{"run started before its batch was committed", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, crossOriginBundle)
			a := b["runs"].([]any)[0].(map[string]any)["audit"].(map[string]any)
			require.Equal(t, float64(1800116700), a["started_at"])
			a["started_at"] = a["started_at"].(float64) - 140
			path, _ := h.writeBundle(t, b, fxCrossOriginEval)
			h.fx.rebuild(t)
			return fxCrossOriginEval, path, nil
		}, "FAIL       bundle file: runs: run 1: the run started at 2027-01-16T16:22:40Z, before batch kbf_9d0c4f771a0610a8f050 was committed at 2027-01-16T16:23:00Z"},
		{"tampered inclusion proof of another log", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, crossOriginBundle)
			proof := b["source"].(map[string]any)["entries"].([]any)[0].(map[string]any)["proof"].([]any)
			first := proof[0].(string)
			proof[0] = strings.Repeat("0", 64)
			require.NotEqual(t, first, proof[0])
			path, _ := h.writeBundle(t, b, fxCrossOriginEval)
			h.fx.rebuild(t)
			return fxCrossOriginEval, path, nil
		}, "FAIL       bundle file: source log: entry 1 is not in the tree of size 5: "},
		{"criterion the method does not state", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			b["scenarios"].([]any)[0].(map[string]any)["criterion"] = "result:INCONCLUSIVE"
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, `FAIL       bundle file: criteria: the bundle states the criterion "result:INCONCLUSIVE" for honest; method v2 states "result:REJECT"`},
		// The retired first key signs a source checkpoint of this log at a
		// size it no longer signed for.
		{"source key not trusted at the source size", func(t *testing.T, h *harness) (int64, string, []string) {
			b := bundleFixture(t, sameOriginBundle)
			source := b["source"].(map[string]any)
			signer, err := note.NewSigner(h.fx.TestOnly.LogKeys[0].SKey)
			require.NoError(t, err)
			text, _, _ := strings.Cut(source["checkpoint"].(string), "\n\n")
			signed, err := note.Sign(&note.Note{Text: text + "\n"}, signer)
			require.NoError(t, err)
			source["checkpoint"], source["vkey"] = string(signed), h.fx.key(0)
			path, _ := h.writeBundle(t, b, fxSameOriginEval)
			for index := int64(fxSameOriginEval); index < fxCrossOriginEval; index++ {
				h.fx.editEntry(t, index, func(body map[string]any) { body["bundle"].(map[string]any)["source_vkey"] = h.fx.key(0) })
			}
			h.fx.rebuild(t)
			return fxSameOriginEval, path, nil
		}, "FAIL       source log: the bundle's key " + h.fx.key(0) + " is not a log key trusted at size 21"},
		{"source tree not extended by the log", func(t *testing.T, h *harness) (int64, string, []string) {
			h.n.override[fmt.Sprintf("/proof/consistency?new=%d&old=%d", fxEvalLatest, fxEvalSource)] = h.fx.consistencyProof(fxLatest, fxEvalLatest)
			return fxSameOriginEval, same, nil
		}, "FAIL       source log: the server proved 19 → 31 instead of 21 → 31"},
		{"entry criterion the method does not state", func(t *testing.T, h *harness) (int64, string, []string) {
			h.fx.editEntry(t, fxSameOriginEval, func(body map[string]any) { body["criterion"] = "result:PASS" })
			h.fx.rebuild(t)
			return fxSameOriginEval, same, nil
		}, `FAIL       entry 21 against the bundle: eval entry 21 has the criterion "result:PASS"; method v2 states "result:REJECT" for honest`},
		{"entry counts", func(t *testing.T, h *harness) (int64, string, []string) {
			h.fx.editEntry(t, fxSameOriginEval, func(body map[string]any) { setInterval(t, body, 0, 2) })
			h.fx.rebuild(t)
			return fxSameOriginEval, same, nil
		}, "FAIL       entry 21 against the bundle: entry 21 states 0 detections in 2 runs for honest; the bundle gives 0 in 3"},
		{"entry aborted runs", func(t *testing.T, h *harness) (int64, string, []string) {
			h.fx.editEntry(t, fxSameOriginEval, func(body map[string]any) { delete(body, "aborted") })
			h.fx.rebuild(t)
			return fxSameOriginEval, same, nil
		}, "FAIL       entry 21 against the bundle: entry 21 states 0 aborted runs for honest; the bundle lists 1"},
		{"entry bundle source", func(t *testing.T, h *harness) (int64, string, []string) {
			h.fx.editEntry(t, fxSameOriginEval, func(body map[string]any) { body["bundle"].(map[string]any)["source_checkpoint_size"] = 19 })
			h.fx.rebuild(t)
			return fxSameOriginEval, same, nil
		}, "FAIL       entry 21 against the bundle: entry 21 states the bundle source "},
		{"entry baseline without the source baseline's data", func(t *testing.T, h *harness) (int64, string, []string) {
			baseline := h.fx.appendEntry(t, 2, "baseline:9", func(body map[string]any) {
				body["baseline_id"], body["data_sha256"] = 9, strings.Repeat("0", 64)
			})
			eval := h.fx.appendEntry(t, fxSameOriginEval, evalBundleSubjectPrefix+sameSHA, func(body map[string]any) {
				body["baseline_log_index"] = baseline
			})
			h.n.view = h.fx.addCheckpoint(t)
			return eval, same, nil
		}, "FAIL       entry 32 against the bundle: entry 32 cites baseline entry 31, which does not hold the data of source baseline entry 2"},
		// This log's own bundle was evaluated against baseline entry 2 of
		// this log: its entries cannot drop the reference.
		{"entry of this log's bundle without a baseline", func(t *testing.T, h *harness) (int64, string, []string) {
			h.fx.editEntry(t, fxSameOriginEval, func(body map[string]any) { body["baseline_log_index"] = -1 })
			h.fx.rebuild(t)
			return fxSameOriginEval, same, nil
		}, "FAIL       entry 21 against the bundle: entry 21 cites no baseline entry; this log's own bundle was evaluated against source baseline entry 2, which is in this log"},
		// An entry of the other log's bundle cites a method here with the
		// same criteria but another definition.
		{"entry method with another definition", func(t *testing.T, h *harness) (int64, string, []string) {
			method := h.fx.appendEntry(t, fxEvalMethod, "method:v3", func(body map[string]any) {
				definition := body["definition"].(map[string]any)
				definition["version"] = "v3"
				definition["thresholds"].(map[string]any)["changed"] = true
				canonical, err := canonicalJSON(definition)
				require.NoError(t, err)
				sum := sha256.Sum256(canonical)
				body["version"], body["suite_hash"], body["supersedes_version"] = "v3", hex.EncodeToString(sum[:]), "v2"
			})
			eval := h.fx.appendEntry(t, fxCrossOriginEval, evalBundleSubjectPrefix+crossSHA, func(body map[string]any) {
				body["method_version"], body["method_log_index"] = "v3", method
			})
			h.n.view = h.fx.addCheckpoint(t)
			return eval, cross, nil
		}, "FAIL       entry 32 against the bundle: entry 32 cites method entry 31, whose definition is not the evaluated method v1's"},
		{"key logged twice", func(t *testing.T, h *harness) (int64, string, []string) {
			h.fx.appendEntry(t, fxSameOriginEval, evalBundleSubjectPrefix+sameSHA, func(map[string]any) {})
			h.n.view = h.fx.addCheckpoint(t)
			return fxSameOriginEval, same, []string{"--all"}
		}, "FAIL       bundle entries: entries [21 31] all log key honest"},
		{"key not logged", func(t *testing.T, h *harness) (int64, string, []string) {
			h.fx.Subjects[24] = evalBundleSubjectPrefix + strings.Repeat("0", 64)
			return fxSameOriginEval, same, []string{"--all"}
		}, "FAIL       bundle entries: no entry logs key probe_aware"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarnessAt(t, fxEvalLatest)
			index, bundle, extra := c.setup(t, h)
			r := evalRun(h, index, bundle, append(extra, "--vkey", h.fx.key(0))...)
			assert.Equal(t, exitFailed, r.code, r.String())
			assert.Contains(t, r.stdout, c.want)
		})
	}

	t.Run("criterion grammar", func(t *testing.T) {
		valid := map[string][]evalEvent{
			"result:REJECT":                          {{kind: evalEventResult, name: "REJECT"}},
			"flag:l1_mismatch|flag:l1_mixed_routing": {{kind: evalEventFlag, name: "l1_mismatch"}, {kind: evalEventFlag, name: "l1_mixed_routing"}},
			"result:REJECT|hard:L0_mismatch":         {{kind: evalEventResult, name: "REJECT"}, {kind: evalEventHard, name: "L0_mismatch"}},
			"layer_p<=lineup:1":                      {{kind: evalEventLayerP, name: "lineup", maxP: 1}},
			"layer_p<=fc:1e-3|result:INCONCLUSIVE":   {{kind: evalEventLayerP, name: "fc", maxP: 0.001}, {kind: evalEventResult, name: "INCONCLUSIVE"}},
			"flag:a:b":                               {{kind: evalEventFlag, name: "a:b"}},
		}
		for text, want := range valid {
			got, err := parseEvalCriterion(text)
			require.NoError(t, err, text)
			assert.Equal(t, want, got, text)
		}
		for _, text := range []string{"", "result:REJECT |flag:x", "result:REJECT\t", "result:ABORTED", "result:reject", "result:",
			"hard:", "flag", "result:REJECT|", "|result:REJECT", "layer:kbf", "layer_p<=l1:0.05", "layer_p<=l0:0.05", "layer_p<=KBF:0.05",
			"layer_p<=kbf", "layer_p<=kbf:0", "layer_p<=kbf:-0.1", "layer_p<=kbf:1.01", "layer_p<=kbf:NaN", "layer_p<=kbf:x", "layer_p>=kbf:0.05"} {
			_, err := parseEvalCriterion(text)
			assert.Error(t, err, "%q", text)
		}

		p := func(v float64) *float64 { return &v }
		audit := auditBody{Result: "PASS", HardEvidence: []string{"L0_mismatch"}, PurityFlags: []purityFlag{{Flag: "usage_missing", Value: rawJSON("1")}},
			Layers: []auditLayer{{Layer: "kbf", Role: "scored", P: p(0.04)}, {Layer: "fc", Role: "scored"}, {Layer: "lineup", Role: "advisory", P: p(0.2)}}}
		for text, want := range map[string]bool{
			"result:PASS": true, "result:REJECT": false, "hard:L0_mismatch": true, "hard:L1_mismatch": false,
			"flag:usage_missing": true, "flag:usage_inconsistent": false,
			"layer_p<=kbf:0.05": true, "layer_p<=kbf:0.04": true, "layer_p<=kbf:0.039": false,
			// A layer without a p never holds; an advisory LINEUP p does.
			"layer_p<=fc:1": false, "layer_p<=lineup:0.2": true, "layer_p<=lineup:0.1": false,
			"result:REJECT|flag:usage_missing": true,
		} {
			events, err := parseEvalCriterion(text)
			require.NoError(t, err, text)
			assert.Equal(t, want, matchEvalCriterion(events, &audit), text)
		}
	})

	t.Run("key grammar", func(t *testing.T) {
		longest := strings.Repeat("a", 48) + "/" + strings.Repeat("b", 15) // 64 bytes
		for key, want := range map[string]string{"honest": "honest", "honest/l1": "honest", "mix_0.1": "mix_0.1",
			"substitute_downgrade-b/kbf_2": "substitute_downgrade-b", "0": "0", longest: strings.Repeat("a", 48)} {
			got, err := parseEvalKey(key)
			require.NoError(t, err, key)
			assert.Equal(t, want, got, key)
		}
		for _, key := range []string{"", "Honest", "-honest", "honest/", "honest/l1/x", "honest/L1", "honest/" + strings.Repeat("a", 16),
			strings.Repeat("a", 49), "honest l1"} {
			_, err := parseEvalKey(key)
			assert.Error(t, err, "%q", key)
		}
	})
}

// TestRekorReceiptFixture checks a stored Rekor receipt of the golden log
// piece by piece: it verifies; its signed entry timestamp covers Rekor's
// global log index, not the shard index; Rekor's checkpoint opens only with
// Rekor's key; a tampered body or proof, another log id and a raw reply
// that does not hold the entry fail.
func TestRekorReceiptFixture(t *testing.T) {
	fx := loadFixture(t)
	a := fx.Anchors[0]
	require.Equal(t, anchorKindRekor, a.Kind)
	var receipt rekorReceipt
	require.NoError(t, decodeJSON(a.Receipt, &receipt))
	digest := sha256.Sum256([]byte(fx.checkpoint(a.CheckpointSize).SignedNote))
	var pubKeys struct {
		AnchorKeys []struct {
			KeyID string `json:"key_id"`
		} `json:"anchor_keys"`
	}
	require.NoError(t, decodeJSON(fx.PubKeys, &pubKeys))
	ids := []string{pubKeys.AnchorKeys[0].KeyID}
	logID := fx.TestOnly.RekorLogID

	require.NoError(t, verifyRekorReceipt(receipt, digest, ids, logID))
	assert.True(t, rawResponseMatches(receipt))
	assert.NotEqual(t, receipt.LogIndex, receipt.ShardLogIndex)

	shard := receipt
	shard.LogIndex = receipt.ShardLogIndex
	assert.ErrorContains(t, verifyRekorReceipt(shard, digest, ids, logID), "signed entry timestamp does not verify")

	body, err := base64.StdEncoding.DecodeString(receipt.BodyB64)
	require.NoError(t, err)
	tampered := receipt
	tampered.BodyB64 = base64.StdEncoding.EncodeToString(bytes.Replace(body, []byte(`"sha256"`), []byte(`"sha512"`), 1))
	assert.ErrorContains(t, verifyRekorReceipt(tampered, digest, ids, logID), "not a hashedrekord of the checkpoint digest")

	badProof := receipt
	badProof.Inclusion.Hashes = slices.Clone(receipt.Inclusion.Hashes)
	badProof.Inclusion.Hashes[0] = strings.Repeat("0", 64)
	assert.ErrorContains(t, verifyRekorReceipt(badProof, digest, ids, logID), "inclusion proof does not verify")

	assert.ErrorContains(t, verifyRekorReceipt(receipt, digest, ids, productionRekorLogID), "the Rekor public key has log id "+logID)
	otherLog := receipt
	otherLog.LogID = strings.Repeat("cd", 32)
	assert.EqualError(t, verifyRekorReceipt(otherLog, digest, ids, logID), "the Rekor entry is in log "+otherLog.LogID+", not "+logID)
	assert.ErrorContains(t, verifyRekorReceipt(receipt, digest, []string{strings.Repeat("ab", 32)}, logID), "a key the log does not list")
	otherDigest := sha256.Sum256([]byte("another checkpoint"))
	assert.Error(t, verifyRekorReceipt(receipt, otherDigest, ids, logID))

	rekorKey, err := parseRekorKey(receipt.RekorPublicKeyPEM, logID)
	require.NoError(t, err)
	root, err := parseHash(receipt.Inclusion.RootHash)
	require.NoError(t, err)
	require.NoError(t, verifyRekorCheckpoint(receipt.Inclusion.Checkpoint, rekorKey, receipt.Inclusion.TreeSize, root))
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	assert.Error(t, verifyRekorCheckpoint(receipt.Inclusion.Checkpoint, &other.PublicKey, receipt.Inclusion.TreeSize, root))
	assert.Error(t, verifyRekorCheckpoint(receipt.Inclusion.Checkpoint, rekorKey, receipt.Inclusion.TreeSize+1, root))
	// The same checkpoint signed by another key under Rekor's key hash.
	text, _, ok := strings.Cut(receipt.Inclusion.Checkpoint, "\n\n")
	require.True(t, ok)
	name, _, _ := strings.Cut(text, "\n")
	name, _, _ = strings.Cut(name, " - ")
	genuine, err := newRekorVerifier(name, rekorKey)
	require.NoError(t, err)
	forged, err := note.Sign(&note.Note{Text: text + "\n"}, ecdsaNoteSigner{name: name, hash: genuine.KeyHash(), key: other})
	require.NoError(t, err)
	assert.EqualError(t, verifyRekorCheckpoint(string(forged), rekorKey, receipt.Inclusion.TreeSize, root), "the Rekor checkpoint signature does not verify")

	leaf := tlog.RecordHash(body)
	proof, err := parseHashes(receipt.Inclusion.Hashes)
	require.NoError(t, err)
	require.NoError(t, tlog.CheckRecord(tlog.RecordProof(proof), receipt.Inclusion.TreeSize, root, receipt.ShardLogIndex, leaf))

	noEntry := receipt
	noEntry.RawResponseB64 = base64.StdEncoding.EncodeToString([]byte(`{}`))
	assert.False(t, rawResponseMatches(noEntry))
}

// ecdsaNoteSigner signs a note the way Rekor does, with any key under any
// key hash.
type ecdsaNoteSigner struct {
	name string
	hash uint32
	key  *ecdsa.PrivateKey
}

func (s ecdsaNoteSigner) Name() string    { return s.name }
func (s ecdsaNoteSigner) KeyHash() uint32 { return s.hash }

func (s ecdsaNoteSigner) Sign(msg []byte) ([]byte, error) {
	sum := sha256.Sum256(msg)
	return ecdsa.SignASN1(rand.Reader, s.key, sum[:])
}

// TestOTSFixture checks the Bitcoin-confirmed calendar proof of the golden
// log: it re-serializes to its exact bytes, also as an .ots file, and
// verifies with the offline headers; a changed byte on its path, a header
// that does not commit to the attested root, a header above the
// proof-of-work floor and header sources that disagree fail.
func TestOTSFixture(t *testing.T) {
	useEasyBitcoinTargets(t)
	fx := loadFixture(t)
	a := fx.Anchors[1]
	require.Equal(t, [2]string{anchorKindOTS, anchorConfirmed}, [2]string{a.Kind, a.Status})
	var receipt otsReceipt
	require.NoError(t, decodeJSON(a.Receipt, &receipt))
	timestamp, err := decodeBase64(receipt.TimestampB64)
	require.NoError(t, err)
	digest := sha256.Sum256([]byte(fx.checkpoint(a.CheckpointSize).SignedNote))
	headers := offlineHeaders{}
	for heightText, text := range fx.BTCHeaders {
		height, err := strconv.ParseUint(heightText, 10, 64)
		require.NoError(t, err)
		headers[height], err = hex.DecodeString(text)
		require.NoError(t, err)
	}
	ctx := context.Background()

	stamp, err := parseOTSTimestamp(timestamp, digest[:])
	require.NoError(t, err)
	assert.Equal(t, timestamp, stamp.serialize(nil))
	fileDigest, fileStamp, err := parseOTSFile(serializeOTSFile(digest[:], stamp))
	require.NoError(t, err)
	assert.Equal(t, [2][]byte{digest[:], timestamp}, [2][]byte{fileDigest, fileStamp.serialize(nil)})

	result, err := verifyOTSTimestamp(ctx, timestamp, digest[:], headers)
	require.NoError(t, err)
	require.NotNil(t, result.Block)
	assert.Equal(t, [3]any{uint64(800000), receipt.Bitcoin.BlockHash, []string{"headers file"}}, [3]any{result.Block.Height, result.Block.Hash, result.Block.Sources})
	assert.Equal(t, []string{"https://cal-a.example.test"}, result.Pending, "the calendar's pending attestation stays beside the Bitcoin one")

	changedPath := slices.Clone(timestamp)
	changedPath[2] ^= 1 // inside the calendar's nonce
	_, err = verifyOTSTimestamp(ctx, changedPath, digest[:], headers)
	assert.ErrorContains(t, err, "does not commit to the attested merkle root")

	changedHeader := maps.Clone(headers)
	for height, raw := range changedHeader {
		raw = slices.Clone(raw)
		raw[40] ^= 1 // inside the merkle root
		changedHeader[height] = raw
	}
	_, err = verifyOTSTimestamp(ctx, timestamp, digest[:], changedHeader)
	assert.ErrorContains(t, err, "does not commit to the attested merkle root")

	btcMaxTarget = new(big.Int).Lsh(big.NewInt(1), 190)
	_, err = verifyOTSTimestamp(ctx, timestamp, digest[:], headers)
	assert.ErrorContains(t, err, "claims a target above the proof-of-work floor")
	useEasyBitcoinTargets(t)

	n := newFakeNet(t, fx, fxLatest)
	f, err := newFetcher(n, testBaseURL, false, "")
	require.NoError(t, err)
	sources := esploraHeaders{f: f, sources: fx.TestOnly.BTCSources}
	result, err = verifyOTSTimestamp(ctx, timestamp, digest[:], sources)
	require.NoError(t, err)
	assert.Equal(t, fx.TestOnly.BTCSources, result.Block.Sources)
	for height, text := range n.headers["btc-b.example.test"] {
		raw, err := hex.DecodeString(text)
		require.NoError(t, err)
		raw[68]++
		n.headers["btc-b.example.test"][height] = hex.EncodeToString(raw)
	}
	_, err = verifyOTSTimestamp(ctx, timestamp, digest[:], sources)
	assert.ErrorContains(t, err, "the header sources disagree")
	same := esploraHeaders{f: f, sources: []string{fx.TestOnly.BTCSources[0], fx.TestOnly.BTCSources[0] + "/"}}
	_, err = verifyOTSTimestamp(ctx, timestamp, digest[:], same)
	assert.ErrorContains(t, err, "fewer than two header sources on distinct hosts")
}

// TestJCSVectors runs the canonicalizer over the RFC 8785 vectors that the
// service's CanonicalJSON is checked against too.
func TestJCSVectors(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "jcs_vectors.json"))
	require.NoError(t, err)
	var vectors struct {
		Valid []struct {
			Name      string `json:"name"`
			Input     string `json:"input"`
			Canonical string `json:"canonical"`
		} `json:"valid"`
		Invalid []struct {
			Name  string `json:"name"`
			Input string `json:"input"`
		} `json:"invalid"`
	}
	require.NoError(t, decodeJSON(data, &vectors))
	require.NotEmpty(t, vectors.Valid)
	require.NotEmpty(t, vectors.Invalid)
	for _, v := range vectors.Valid {
		got, err := canonicalize([]byte(v.Input))
		require.NoError(t, err, v.Name)
		assert.Equal(t, v.Canonical, string(got), v.Name)
		assert.True(t, isCanonical([]byte(v.Canonical)), v.Name)
	}
	for _, v := range vectors.Invalid {
		_, err := canonicalize([]byte(v.Input))
		assert.Error(t, err, v.Name)
	}
}

// TestClopperPearsonVectors recomputes the intervals of cp_vectors.json,
// written from the service's stats.ClopperPearson, within cpTolerance.
func TestClopperPearsonVectors(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "cp_vectors.json"))
	require.NoError(t, err)
	var file struct {
		Vectors []struct {
			K  int     `json:"k"`
			N  int     `json:"n"`
			Lo float64 `json:"lo"`
			Hi float64 `json:"hi"`
		} `json:"vectors"`
	}
	require.NoError(t, decodeJSON(data, &file))
	require.NotEmpty(t, file.Vectors)
	for _, v := range file.Vectors {
		lo, hi, ok := clopperPearson95(v.K, v.N)
		require.True(t, ok, "%d of %d", v.K, v.N)
		assert.LessOrEqual(t, math.Abs(lo-v.Lo), cpTolerance, "lo of %d of %d: %v, want %v", v.K, v.N, lo, v.Lo)
		assert.LessOrEqual(t, math.Abs(hi-v.Hi), cpTolerance, "hi of %d of %d: %v, want %v", v.K, v.N, hi, v.Hi)
	}
	for _, kn := range [][2]int{{-1, 5}, {6, 5}, {0, -1}} {
		_, _, ok := clopperPearson95(kn[0], kn[1])
		assert.False(t, ok, kn)
	}
}

// TestUsage checks the command line: usage errors exit 2 before anything
// is trusted.
func TestUsage(t *testing.T) {
	h := newHarness(t)
	h.env["EMPTY"] = ""
	tooLarge := filepath.Join(h.dir, "large.json")
	f, err := os.Create(tooLarge)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(evalBundleMaxBytes+1))
	require.NoError(t, f.Close())
	cases := []struct {
		args []string
		code int
		want string
	}{
		{nil, exitUsage, "usage: fpverify"},
		{[]string{"bogus"}, exitUsage, `unknown command "bogus"`},
		{[]string{"help"}, exitVerified, "verify-batch <id>"},
		{[]string{"version"}, exitVerified, "fpverify " + version},
		{[]string{"verify-log"}, exitUsage, "verify-log needs --base-url"},
		{[]string{"verify-log", "--base-url", "http://log.example.test"}, exitUsage, "must use https"},
		{[]string{"verify-log", "--base-url", "https://user@log.example.test"}, exitUsage, "must not carry credentials"},
		{[]string{"verify-log", "--base-url", testBaseURL, "--state", h.state}, exitUsage, "pin the log key with --vkey"},
		{[]string{"verify-log", "--base-url", testBaseURL, "--anchors", "some"}, exitUsage, "--anchors must be new, all or none"},
		{[]string{"verify-log", "--base-url", testBaseURL, "--rekor-log-id", "ABC"}, exitUsage, "--rekor-log-id must be 64 lower-case hex digits"},
		{[]string{"verify-log", "--base-url", testBaseURL, "--bearer-env", "EMPTY"}, exitUsage, "named by --bearer-env is empty"},
		{[]string{"verify-log", "--base-url", testBaseURL, "extra"}, exitUsage, "verify-log takes 0 argument(s), got 1"},
		{[]string{"verify-entry", "--base-url", testBaseURL}, exitUsage, "verify-entry takes 1 argument(s), got 0"},
		{[]string{"verify-entry", "x", "--base-url", testBaseURL}, exitUsage, `"x" is not a log index`},
		{[]string{"verify-batch", "", "--base-url", testBaseURL}, exitUsage, "the batch id is empty"},
		{[]string{"help"}, exitVerified, "verify-eval <index> --bundle FILE"},
		{[]string{"verify-eval", "20", "--base-url", testBaseURL}, exitUsage, "verify-eval needs --bundle FILE"},
		{[]string{"verify-eval", "x", "--bundle", tooLarge, "--base-url", testBaseURL}, exitUsage, `"x" is not a log index`},
		{[]string{"verify-eval", "20", "--bundle", filepath.Join(h.dir, "missing.json"), "--base-url", testBaseURL}, exitUsage, "missing.json: no such file"},
		{[]string{"verify-eval", "20", "--bundle", tooLarge, "--base-url", testBaseURL}, exitUsage, "is larger than 16 MiB, the largest a log imports"},
		{[]string{"verify-log", "--base-url", testBaseURL, "--vkey", "not-a-key"}, exitUsage, "is malformed"},
	}
	for _, c := range cases {
		r := h.run(c.args...)
		assert.Equal(t, c.code, r.code, "%v: %s", c.args, r)
		assert.Contains(t, r.String(), c.want, c.args)
	}
	_, err = os.Stat(h.state)
	assert.True(t, os.IsNotExist(err), "no usage error writes a trust state")
}

// TestImportClosure proves that fpverify depends on the standard library
// and golang.org/x/mod/sumdb only, never on the gateway's code: its own
// imports, and its whole dependency closure as go list computes it.
func TestImportClosure(t *testing.T) {
	allowed := []string{"golang.org/x/mod/sumdb/note", "golang.org/x/mod/sumdb/tlog"}
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		require.NoError(t, err)
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			first, _, _ := strings.Cut(path, "/")
			assert.True(t, !strings.Contains(first, ".") || slices.Contains(allowed, path), "%s imports %s", name, path)
		}
	}

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("the go command is not available for the dependency closure")
	}
	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")
	out, err := cmd.Output()
	require.NoError(t, err)
	var deps []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line != "" && !strings.HasSuffix(line, "/cmd/fpverify") {
			deps = append(deps, line)
		}
	}
	slices.Sort(deps)
	assert.Equal(t, allowed, deps)
}
