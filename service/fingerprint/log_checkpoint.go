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
	"encoding/base64"
	"encoding/hex"
	"fmt"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"golang.org/x/mod/sumdb/note"
	"golang.org/x/mod/sumdb/tlog"
)

// logNoticeSubject is the subject, and so the dedupe key, of the log's
// root notices.
const logNoticeSubject = "log"

// The Problem parameter of a log_key_problem notice.
const (
	logKeyProblemMissing  = "missing"
	logKeyProblemMismatch = "mismatch"
	logKeyProblemNoSigner = "no_signer"
)

// logRootNotice is NotifyRoot; tests replace it with a recorder.
var logRootNotice = NotifyRoot

var errLogSelfCheckFailed = common.NewMessage("The transparency log failed its self-check")

// CheckpointResult is what SignCheckpoint did.
type CheckpointResult struct {
	TreeSize int64  `json:"tree_size"`
	RootHash string `json:"root_hash"`
	Created  bool   `json:"created"`
}

// SignCheckpoint signs and stores a checkpoint of the committed tree, a
// C2SP signed note "<origin>\n<size>\n<base64 root>\n", unless the newest
// checkpoint already has that size. It first logs the active method version
// and baselines that are still unlogged (ReconcileLog), so an activation
// whose own reconciliation failed is logged by the next checkpoint task at
// the latest. It checks the stored tree: the root recomputed from
// fp_log_hashes must equal the state's root, and the tree must extend the
// newest checkpoint's tree. It signs with the configured keys listed in the
// newest keys entry before the tree's end; a failed check or a key problem
// signs nothing and sends a root notice.
func SignCheckpoint(ctx context.Context) (CheckpointResult, error) {
	if _, err := ReconcileLog(ctx); err != nil {
		common.SysError(common.LogText("fingerprint log checkpoint: active rows are not logged yet: %s", err.Error()))
	}
	current, err := LoadLogSigner(false)
	if err != nil {
		return CheckpointResult{}, sendLogNotice(NoticeLogKeyProblem, map[string]any{"Problem": logKeyProblemMissing}, err)
	}
	if current == nil {
		return CheckpointResult{}, sendLogNotice(NoticeLogKeyProblem, map[string]any{"Problem": logKeyProblemMissing}, ErrLogSignerMissing)
	}
	previous, err := LoadLogSigner(true)
	if err != nil {
		return CheckpointResult{}, sendLogNotice(NoticeLogKeyProblem, map[string]any{"Problem": logKeyProblemMissing}, err)
	}
	db := model.DB.WithContext(ctx)
	state, err := model.GetFpLogState(db)
	if err != nil {
		return CheckpointResult{}, err
	}
	if state == nil {
		return CheckpointResult{}, ErrLogNotInitialized
	}
	n := state.TreeSize
	result := CheckpointResult{TreeSize: n, RootHash: state.RootHash}
	latest, err := model.GetLatestFpCheckpoint()
	if err != nil {
		return CheckpointResult{}, err
	}
	if latest != nil && latest.TreeSize == n {
		return result, nil
	}
	if current.Origin != state.Origin {
		return CheckpointResult{}, sendLogNotice(NoticeLogKeyProblem, map[string]any{"Problem": logKeyProblemMismatch}, errLogOriginMismatch(current.Origin, state.Origin))
	}

	reader := LogHashReader(db)
	root, err := tlog.TreeHash(n, reader)
	if err != nil || hex.EncodeToString(root[:]) != state.RootHash {
		return CheckpointResult{}, sendLogNotice(NoticeLogSelfCheckFailed, map[string]any{"Size": n}, errLogSelfCheckFailed)
	}
	if latest != nil {
		oldRoot, err := parseLogHash(latest.RootHash)
		if err != nil || latest.TreeSize > n {
			return CheckpointResult{}, sendLogNotice(NoticeLogSelfCheckFailed, map[string]any{"Size": n}, errLogSelfCheckFailed)
		}
		proof, err := tlog.ProveTree(n, latest.TreeSize, reader)
		if err != nil || tlog.CheckTree(proof, n, root, latest.TreeSize, oldRoot) != nil {
			return CheckpointResult{}, sendLogNotice(NoticeLogSelfCheckFailed, map[string]any{"Size": n}, errLogSelfCheckFailed)
		}
	}

	_, keys, err := latestLogKeys(db, n)
	if err != nil {
		return CheckpointResult{}, err
	}
	var signers []note.Signer
	for _, vkey := range keys.LogVerifierKeys {
		switch {
		case current.VKey == vkey:
			signers = append(signers, current.Signer)
		case previous != nil && previous.VKey == vkey && previous.Origin == state.Origin:
			signers = append(signers, previous.Signer)
		}
	}
	if len(signers) == 0 {
		return CheckpointResult{}, sendLogNotice(NoticeLogKeyProblem, map[string]any{"Problem": logKeyProblemNoSigner}, errLogSignerNotListed)
	}
	body := fmt.Sprintf("%s\n%d\n%s\n", state.Origin, n, base64.StdEncoding.EncodeToString(root[:]))
	signed, err := note.Sign(&note.Note{Text: body}, signers...)
	if err != nil {
		return CheckpointResult{}, err
	}
	created, err := model.InsertFpCheckpoint(db, &model.FpCheckpoint{
		TreeSize: n, RootHash: state.RootHash, SignedNote: string(signed), CreatedAt: CurrentDeps().Now().Unix(),
	})
	if err != nil {
		return CheckpointResult{}, err
	}
	if created {
		common.SysLog(common.LogText("fingerprint log checkpoint signed: size=%d root=%s", n, state.RootHash))
	}
	result.Created = created
	return result, nil
}

var errLogSignerNotListed = common.NewMessage("No configured transparency log signing key is listed in the log")

// sendLogNotice sends the root notice kind about the log with params and
// returns err, the failure to report. SignCheckpoint runs outside any
// transaction, as NotifyRoot requires.
func sendLogNotice(kind string, params map[string]any, err error) error {
	if _, notifyErr := logRootNotice(kind, logNoticeSubject, params); notifyErr != nil {
		common.SysError(common.LogText("fingerprint log notice %s could not be sent: %s", kind, notifyErr.Error()))
	}
	return err
}
