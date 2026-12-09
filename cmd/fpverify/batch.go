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
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"golang.org/x/mod/sumdb/tlog"
)

// batchLeaf is one leaf of a batch tree: RFC 8785 canonical JSON of the
// batch id, the batch nonce and one item.
type batchLeaf struct {
	BatchID string  `json:"batch_id"`
	Nonce   string  `json:"nonce"`
	Item    rawJSON `json:"item"`
}

// batchRoot recomputes the hex RFC 6962 root of a revealed batch: one leaf
// per item, in item order.
func batchRoot(c batchContent) (string, error) {
	if c.BatchID == "" || len(c.Items) == 0 {
		return "", fmt.Errorf("batch %q needs an id and at least one item", c.BatchID)
	}
	if _, err := hex.DecodeString(c.Nonce); err != nil || c.Nonce == "" {
		return "", fmt.Errorf("batch %s has no hex nonce", c.BatchID)
	}
	var tree memoryTree
	for i, item := range c.Items {
		canonicalItem, err := canonicalize(item)
		if err != nil {
			return "", fmt.Errorf("batch %s item %d: %w", c.BatchID, i, err)
		}
		leaf, err := canonicalJSON(batchLeaf{BatchID: c.BatchID, Nonce: c.Nonce, Item: canonicalItem})
		if err != nil {
			return "", fmt.Errorf("batch %s item %d: %w", c.BatchID, i, err)
		}
		if err := tree.addLeafHash(tlog.RecordHash(leaf)); err != nil {
			return "", err
		}
	}
	root, err := tree.root()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(root[:]), nil
}

// checkBatchPair checks a batch_reveal entry against its batch_commit
// entry: the reveal names the commit and its root; the revealed content
// has the committed id, layer, model, method version and item count, and
// its leaves hash to the committed root. It returns the content.
func checkBatchPair(commitEntry, revealEntry *logEntry) (*batchContent, error) {
	var commit batchCommitBody
	if err := commitEntry.body(&commit); err != nil {
		return nil, err
	}
	var reveal batchRevealBody
	if err := revealEntry.body(&reveal); err != nil {
		return nil, err
	}
	if reveal.CommitLogIndex != commitEntry.Index || commitEntry.Index >= revealEntry.Index {
		return nil, fmt.Errorf("batch_reveal entry %d names commit %d, not the earlier batch_commit entry %d", revealEntry.Index, reveal.CommitLogIndex, commitEntry.Index)
	}
	if reveal.BatchID != commit.BatchID || !strings.EqualFold(reveal.MerkleRoot, commit.MerkleRoot) {
		return nil, fmt.Errorf("batch_reveal entry %d (batch %s, root %s) does not match batch_commit entry %d (batch %s, root %s)",
			revealEntry.Index, reveal.BatchID, reveal.MerkleRoot, commitEntry.Index, commit.BatchID, commit.MerkleRoot)
	}
	var content batchContent
	if err := decodeJSON(reveal.Content, &content); err != nil {
		return nil, fmt.Errorf("batch_reveal entry %d: the content does not decode: %w", revealEntry.Index, err)
	}
	switch {
	case content.BatchID != commit.BatchID:
		return nil, fmt.Errorf("batch_reveal entry %d reveals batch %s for batch %s", revealEntry.Index, content.BatchID, commit.BatchID)
	case content.Layer != commit.Layer:
		return nil, fmt.Errorf("batch %s: the revealed layer %s is not the committed layer %s", commit.BatchID, content.Layer, commit.Layer)
	case content.ModelKey != commit.Model:
		return nil, fmt.Errorf("batch %s: the revealed model %s is not the committed model %s", commit.BatchID, content.ModelKey, commit.Model)
	case content.MethodVersion != commit.MethodVersion:
		return nil, fmt.Errorf("batch %s: the revealed method version %s is not the committed %s", commit.BatchID, content.MethodVersion, commit.MethodVersion)
	case len(content.Items) != commit.ItemCount:
		return nil, fmt.Errorf("batch %s: %d items revealed, %d committed", commit.BatchID, len(content.Items), commit.ItemCount)
	}
	root, err := batchRoot(content)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(root, commit.MerkleRoot) {
		return nil, fmt.Errorf("batch %s: the revealed items hash to %s, not the committed root %s", commit.BatchID, root, commit.MerkleRoot)
	}
	return &content, nil
}

// batchOptions are the options of verify-batch.
type batchOptions struct {
	checkUsage bool
	out        string
}

// verifyBatch is verify-batch after the trust steps: the commit and reveal
// entries of the batch, included in the verified tree, and the revealed
// items' root; with checkUsage the audits that cite the batch.
func (v *verifier) verifyBatch(ctx context.Context, batchID string, opts batchOptions) {
	subject := "batch:" + batchID
	commit, err := v.uniqueEntry(ctx, typeBatchCommit, subject)
	if err != nil {
		v.rep.record("batch commit", err)
		return
	}
	// The subject is the server's index, not part of the entry: the commit
	// it finds must commit the batch asked for. checkBatchPair binds the
	// reveal and its content to this commit.
	var committed batchCommitBody
	if err := commit.body(&committed); err != nil {
		v.rep.fail("batch commit", "%s", err.Error())
		return
	}
	if committed.BatchID != batchID {
		v.rep.fail("batch commit", "entry %d, served for %s, commits batch %s", commit.Index, subject, committed.BatchID)
		return
	}
	v.rep.ok("batch commit", "batch %s committed in entry %d", batchID, commit.Index)
	reveal, err := v.uniqueEntry(ctx, typeBatchReveal, subject)
	if err != nil {
		v.rep.record("batch reveal", err)
		return
	}
	content, err := checkBatchPair(commit, reveal)
	if err != nil {
		v.rep.fail("batch root", "%s", err.Error())
		return
	}
	v.rep.ok("batch root", "the %d items revealed in entry %d hash to the committed root", len(content.Items), reveal.Index)
	if opts.checkUsage {
		v.checkBatchUsage(ctx, batchID, commit, reveal)
	}
	if opts.out != "" {
		var r batchRevealBody
		if err := reveal.body(&r); err != nil {
			v.rep.fail("batch content", "%s", err.Error())
			return
		}
		if err := os.WriteFile(opts.out, r.Content, 0o644); err != nil {
			v.rep.record("batch content", incompletef("write %s: %s", opts.out, err.Error()))
			return
		}
		v.rep.info("batch content", "written to %s", opts.out)
	}
}

// uniqueEntry returns the one entry of typ with subject in the verified
// tree, checked and included.
func (v *verifier) uniqueEntry(ctx context.Context, typ, subject string) (*logEntry, error) {
	var found []*logEntry
	err := v.listEntries(ctx, 0, v.cp.Size, typ, subject, func(e *logEntry) error {
		found = append(found, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch len(found) {
	case 0:
		if typ == typeBatchReveal {
			return nil, incompletef("%s is not revealed in the tree of size %d yet", subject, v.cp.Size)
		}
		return nil, incompletef("the tree of size %d has no %s entry for %s", v.cp.Size, typ, subject)
	case 1:
	default:
		return nil, fmt.Errorf("the log has %d %s entries for %s", len(found), typ, subject)
	}
	if err := v.proveIncluded(ctx, found[0]); err != nil {
		return nil, err
	}
	return found[0], nil
}

// checkBatchUsage checks the audits that cite a batch: each lies between
// its commit and its reveal, and the e2e and confirm runs among them are at
// most the committed max_uses. Channel diagnoses are listed, not counted.
func (v *verifier) checkBatchUsage(ctx context.Context, batchID string, commit, reveal *logEntry) {
	var c batchCommitBody
	if err := commit.body(&c); err != nil {
		v.rep.fail("batch usage", "%s", err.Error())
		return
	}
	var counted, channel []int64
	var problems []string
	err := v.listEntries(ctx, 0, v.cp.Size, typeAudit, "", func(e *logEntry) error {
		var a auditBody
		if err := e.body(&a); err != nil {
			return err
		}
		cites := false
		for _, b := range a.Batches {
			if b.BatchID == batchID {
				cites = true
			}
		}
		if !cites {
			return nil
		}
		if err := v.proveIncluded(ctx, e); err != nil {
			return err
		}
		if e.Index < commit.Index || e.Index > reveal.Index {
			problems = append(problems, fmt.Sprintf("audit entry %d cites the batch outside its commit (%d) and reveal (%d)", e.Index, commit.Index, reveal.Index))
		}
		if countsAgainstUses(a.Kind) {
			counted = append(counted, e.Index)
		} else {
			channel = append(channel, e.Index)
		}
		return nil
	})
	if err != nil {
		v.rep.record("batch usage", err)
		return
	}
	if len(counted) > c.MaxUses {
		problems = append(problems, fmt.Sprintf("%d e2e and confirm audits used the batch, more than its max_uses %d", len(counted), c.MaxUses))
	}
	if len(problems) > 0 {
		v.rep.fail("batch usage", "%s", strings.Join(problems, "; "))
		return
	}
	v.rep.ok("batch usage", "%d of max %d uses by e2e and confirm audits %v; channel audits %v not counted", len(counted), c.MaxUses, counted, channel)
}
