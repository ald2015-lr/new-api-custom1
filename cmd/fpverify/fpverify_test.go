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
	fxAnnotation   = 14
	fxAddKey       = 15 // keys: add_log_key
	fxReveal       = 17 // batch_reveal of k1
	fxSoloKey1     = 15 // the last checkpoint signed by the first key alone
	fxDualSigned   = 16 // the checkpoint signed by both keys
	fxLatest       = 19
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

func loadFixture(t *testing.T) *logFixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "log_v1.json"))
	require.NoError(t, err)
	var fx logFixture
	require.NoError(t, decodeJSONStrict(data, &fx))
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

// editEntry changes entry index and re-canonicalizes it; rebuild makes the
// log consistent again.
func (fx *logFixture) editEntry(t *testing.T, index int64, edit func(body map[string]any)) {
	t.Helper()
	env := fx.envelopeOf(t, index)
	edit(env["body"].(map[string]any))
	canonical, err := canonicalJSON(env)
	require.NoError(t, err)
	fx.Entries[index].CanonicalJSON = string(canonical)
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
	// authorized counts the requests with an Authorization header by host.
	authorized map[string]int
}

func newFakeNet(t *testing.T, fx *logFixture, view int64) *fakeNet {
	n := &fakeNet{t: t, fx: fx, view: view, hidden: map[int64]bool{}, headers: map[string]map[string]string{}, authorized: map[string]int{}}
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
	if height, ok := strings.CutPrefix(r.URL.Path, "/api/block-height/"); ok {
		if text, found := headers[height]; found {
			raw, err := hex.DecodeString(text)
			require.NoError(n.t, err)
			_, _ = w.Write([]byte(blockHash(raw)))
			return
		}
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api/block/"); ok {
		if hash, ok := strings.CutSuffix(rest, "/header"); ok {
			for _, text := range headers {
				raw, err := hex.DecodeString(text)
				require.NoError(n.t, err)
				if blockHash(raw) == hash {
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
	fx := loadFixture(t)
	dir := t.TempDir()
	h := &harness{fx: fx, n: newFakeNet(t, fx, fxLatest), dir: dir, state: filepath.Join(dir, "state", "log.json"), now: fx.TestOnly.ExportedAt,
		env: map[string]string{}}
	text, err := encodeJSON(fx.BTCHeaders)
	require.NoError(t, err)
	h.headers = filepath.Join(dir, "headers.json")
	require.NoError(t, os.WriteFile(h.headers, text, 0o600))
	return h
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

// TestFixtureLayout pins what the tests assume about the golden log.
func TestFixtureLayout(t *testing.T) {
	fx := loadFixture(t)
	var types []string
	for i, e := range fx.Entries {
		require.Equal(t, int64(i), e.Index)
		types = append(types, e.Type)
	}
	assert.Equal(t, []string{"keys", "method", "baseline", "eval", "eval", "batch_commit", "batch_commit", "anchor", "audit", "audit", "audit",
		"state_change", "incident", "drift", "annotation", "keys", "keys", "batch_reveal", "anchor"}, types)
	var sizes []int64
	for _, c := range fx.Checkpoints {
		sizes = append(sizes, c.TreeSize)
	}
	assert.Equal(t, []int64{5, 7, fxSoloKey1, fxDualSigned, 17, 18, fxLatest}, sizes)
	assert.Len(t, fx.Subjects, len(fx.Entries))
	assert.Equal(t, "batch:"+fx.batchID(t, fxFirstCommit), fx.Subjects[fxReveal])
	assert.Len(t, fx.TestOnly.LogKeys, 2)
	assert.Contains(t, fx.Description, "Synthetic")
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
		"ok         anchor coverage: every UTC day from 2027-01-15T08:00:00Z has a verified anchor",
		"ok         full scan: the 15 entries hash to the checkpoint's root",
		"ok         entry rules: every entry is canonical",
		"result: verified (exit 0)")
	info, err := os.Stat(h.state)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	st, err := loadTrustState(h.state)
	require.NoError(t, err)
	assert.Equal(t, [4]int64{15, 15, 7, 0}, [4]int64{st.Checkpoint.Size, st.KeysThrough, st.LastAnchoredSize, int64(len(st.AnchorKeys) - 1)})
	assert.Equal(t, []keyRange{{Key: fx.key(0), FromLogIndex: -1, ToLogIndex: -1}}, st.LogKeys)

	// The grown tree: the rotation is vouched for by the dual-signed
	// checkpoint, the new anchors are checked online.
	h.n.view = fxLatest
	h.env["FP_TOKEN"] = "secret-token"
	second := h.verifyLog("--full", "--rekor-online", "--btc-source", fx.TestOnly.BTCSources[0], "--btc-source", fx.TestOnly.BTCSources[1],
		"--btc-headers", "", "--bearer-env", "FP_TOKEN", "--json")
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
	assert.Equal(t, "the 19 entries hash to the checkpoint's root", lines["full scan"].Detail)
	assert.Equal(t, statusOK, lines["entry rules"].Status, lines["entry rules"].Detail)
	assert.NotContains(t, lines, "anchor 1 (rekor, checkpoint 7)", "--anchors new checks only anchors after the last anchored size")
	assert.Positive(t, h.n.authorized["log.example.test"])
	assert.Equal(t, []string{"log.example.test"}, slices.Collect(maps.Keys(h.n.authorized)), "the token goes to the gateway only")
	assert.NotContains(t, second.String(), "secret-token")
	st, err = loadTrustState(h.state)
	require.NoError(t, err)
	assert.Equal(t, [3]int64{19, 19, 18}, [3]int64{st.Checkpoint.Size, st.KeysThrough, st.LastAnchoredSize})
	assert.Equal(t, []keyRange{{Key: fx.key(0), FromLogIndex: -1, ToLogIndex: 16}, {Key: fx.key(1), FromLogIndex: fxAddKey, ToLogIndex: -1}}, st.LogKeys)

	third := h.verifyLog()
	require.Equal(t, exitVerified, third.code, third.String())
	requireContainsAll(t, third.stdout, "ok         consistency: the tree of size 19 is unchanged", "signed by "+fx.key(1)+"; 0 keys entries applied")
}

// TestVerifyLogRejects runs verify-log on broken variants of the golden log
// and the expected failures (exit 1) and incomplete runs (exit 3).
func TestVerifyLogRejects(t *testing.T) {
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
	citeSecondBatch := func(t *testing.T, h *harness) func(body map[string]any) {
		batch := h.fx.batchID(t, fxSecondCommit)
		return func(body map[string]any) {
			body["batches"] = []any{map[string]any{"batch_id": batch, "commit_log_index": fxSecondCommit, "layer": "kbf"}}
		}
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, h *harness) []string
		code  int
		want  string
		check func(t *testing.T, h *harness)
	}{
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
		}, exitFailed, "the checkpoint of size 15 carries an invalid signature by " + "log.example.test/fingerprint-log", nil},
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
		{"unknown pinned key", func(t *testing.T, h *harness) []string {
			_, vkey, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{9}, 32)), h.fx.Origin)
			require.NoError(t, err)
			h.n.view = fxSoloKey1
			return []string{"--vkey", vkey, "--anchors", "none"}
		}, exitFailed, "FAIL       log keys: " + errKeyChangeUnverified.Error(), nil},
		{"checkpoint signed by an unknown key", func(t *testing.T, h *harness) []string {
			h.pin(t, fxLatest)
			skey, _, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{9}, 32)), h.fx.Origin)
			require.NoError(t, err)
			signer, err := note.NewSigner(skey)
			require.NoError(t, err)
			c := h.fx.checkpoint(fxLatest)
			text, _, _ := strings.Cut(c.SignedNote, "\n\n")
			signed, err := note.Sign(&note.Note{Text: text + "\n"}, signer)
			require.NoError(t, err)
			c.SignedNote = string(signed)
			return []string{"--anchors", "none"}
		}, exitFailed, "the checkpoint of size 19 is not signed by a trusted log key", nil},
		{"key of another origin", func(t *testing.T, h *harness) []string {
			_, vkey, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{9}, 32)), "other.example.test/fingerprint-log")
			require.NoError(t, err)
			return []string{"--vkey", vkey}
		}, exitFailed, "the pinned key names other.example.test/fingerprint-log, but the log's origin is log.example.test/fingerprint-log", nil},
		{"rotation without a checkpoint of the old key", func(t *testing.T, h *harness) []string {
			h.pin(t, fxSoloKey1)
			h.n.view, h.n.hidden[fxDualSigned] = fxLatest, true
			return []string{"--anchors", "none"}
		}, exitFailed, errKeyChangeUnverified.Error(), func(t *testing.T, h *harness) {
			st, err := loadTrustState(h.state)
			require.NoError(t, err)
			assert.Equal(t, int64(fxSoloKey1), st.Checkpoint.Size, "nothing is saved")
		}},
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
		{"e2e audit of a revealed batch", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxE2EAudit, 1, func(map[string]any) {})
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "audit entry 19 (e2e) cites batch ", nil},
		{"channel audit of a revealed batch", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxChannelAudit, 1, func(map[string]any) {})
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "audit entry 19 (channel) cites batch ", nil},
		{"more uses than committed", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxE2EAudit, 3, citeSecondBatch(t, h))
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "was used by 3 e2e and confirm audits [19 20 21], more than its max_uses 2", nil},
		{"channel audits are not counted", func(t *testing.T, h *harness) []string {
			appendAudits(t, h, fxChannelAudit, 3, citeSecondBatch(t, h))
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
		{"evaluation interval", func(t *testing.T, h *harness) []string {
			h.fx.appendEntry(t, 3, "baseline:1", func(body map[string]any) { body["ci_hi"] = body["ci_hi"].(float64) + 0.001 })
			h.n.view = h.fx.addCheckpoint(t)
			return []string{"--vkey", h.fx.key(0), "--anchors", "none", "--full"}
		}, exitFailed, "eval entry 19 states the interval", nil},
		{"anchored digest", func(t *testing.T, h *harness) []string {
			h.fx.Anchors[0].Digest = strings.Repeat("0", 64)
			return []string{"--vkey", h.fx.key(0), "--anchors", "all"}
		}, exitFailed, "anchor 1 (rekor, checkpoint 7): the anchored digest 0000", nil},
		{"Rekor log other than the pinned one", func(t *testing.T, h *harness) []string {
			return []string{"--vkey", h.fx.key(0), "--rekor-log-id", productionRekorLogID}
		}, exitFailed, "this log is not anchored to the pinned Rekor instance", nil},
		{"proof pending for more than 48 hours", func(t *testing.T, h *harness) []string {
			h.now = h.fx.TestOnly.ExportedAt + 17*3600
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--require-ots"}
		}, exitFailed, "FAIL       anchor 3 (ots, checkpoint 7): still pending 49h0m0s after its submission to https://cal-b.example.test", nil},
		{"a day without an anchor", func(t *testing.T, h *harness) []string {
			h.fx.Anchors = slices.DeleteFunc(h.fx.Anchors, func(a anchorView) bool { return a.CheckpointSize == 7 })
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--require-anchors"}
		}, exitFailed, "FAIL       anchor coverage: no verified anchor on 2027-01-15", nil},
		{"a day without an anchor, not required", func(t *testing.T, h *harness) []string {
			h.fx.Anchors = slices.DeleteFunc(h.fx.Anchors, func(a anchorView) bool { return a.CheckpointSize == 7 })
			return []string{"--vkey", h.fx.key(0), "--anchors", "all"}
		}, exitVerified, "warn       anchor coverage: no verified anchor on 2027-01-15", nil},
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
		{"one header source", func(t *testing.T, h *harness) []string {
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--btc-headers", "", "--btc-source", h.fx.TestOnly.BTCSources[0]}
		}, exitIncomplete, "fewer than two header sources on distinct hosts answered for height 800000", nil},
		{"Rekor inconsistent online", func(t *testing.T, h *harness) []string {
			for i := range h.fx.RekorOnline {
				h.fx.RekorOnline[i].Proof.Hashes[0] = strings.Repeat("0", 64)
			}
			return []string{"--vkey", h.fx.key(0), "--anchors", "all", "--rekor-online"}
		}, exitFailed, "Rekor's tree of size 10 is not consistent with the stored tree of size 7", nil},
		{"gateway down", func(t *testing.T, h *harness) []string {
			h.n.view = 99
			return []string{"--vkey", h.fx.key(0)}
		}, exitIncomplete, "incomplete latest checkpoint", nil},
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
// audit, and one changed item byte fails.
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

	// One changed item byte: the reveal no longer matches its commitment.
	changed := newHarness(t)
	changed.fx.editEntry(t, fxReveal, func(body map[string]any) {
		item := body["content"].(map[string]any)["items"].([]any)[0].(map[string]any)
		keys := slices.Sorted(maps.Keys(item))
		for _, key := range keys {
			if s, ok := item[key].(string); ok {
				item[key] = s + "x"
				return
			}
		}
		t.Fatal("the item has no string field")
	})
	changed.fx.rebuild(t)
	r = changed.run("verify-batch", k1, "--base-url", testBaseURL, "--state", changed.state, "--vkey", fx.key(0))
	assert.Equal(t, exitFailed, r.code, r.String())
	assert.Contains(t, r.stdout, "FAIL       batch root: batch "+k1+": the revealed items hash to ")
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

	assert.Error(t, verifyRekorReceipt(receipt, digest, ids, productionRekorLogID))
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

	leaf := tlog.RecordHash(body)
	proof, err := parseHashes(receipt.Inclusion.Hashes)
	require.NoError(t, err)
	require.NoError(t, tlog.CheckRecord(tlog.RecordProof(proof), receipt.Inclusion.TreeSize, root, receipt.ShardLogIndex, leaf))

	noEntry := receipt
	noEntry.RawResponseB64 = base64.StdEncoding.EncodeToString([]byte(`{}`))
	assert.False(t, rawResponseMatches(noEntry))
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
		{[]string{"verify-log", "--base-url", testBaseURL, "--vkey", "not-a-key"}, exitUsage, "is malformed"},
	}
	for _, c := range cases {
		r := h.run(c.args...)
		assert.Equal(t, c.code, r.code, "%v: %s", c.args, r)
		assert.Contains(t, r.String(), c.want, c.args)
	}
	_, err := os.Stat(h.state)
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
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" && !strings.HasSuffix(line, "/cmd/fpverify") {
			deps = append(deps, line)
		}
	}
	slices.Sort(deps)
	assert.Equal(t, allowed, deps)
}
