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
package controller

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/fingerprint"

	"github.com/gin-gonic/gin"
)

// The transparency log endpoints (dt §9): the read-only /api/fingerprints/log
// routes fpverify reads, anonymous only while the log is public, and the
// log administration under /api/fingerprints/admin (model_audit permission). The handlers
// parse parameters and wrap the service functions of log_api.go; nothing
// they return holds key material or a secret.

// fingerprintMaxLogFilterBytes bounds the type, subject and model filters
// of an entries request (the subject column is 160 bytes).
const fingerprintMaxLogFilterBytes = 160

// Cache policies of the public log responses (dt §9.1), applied only while
// the log is public with middleware.AllowSharedCache; a response gated by
// model_audit:read is "private, no-store" (set by
// middleware.FingerprintPublicLog) and, like an error, keeps the
// private-response headers of middleware.NoSharedCache.
const (
	fingerprintLogCacheImmutable = "public, max-age=86400, immutable"
	fingerprintLogCacheShort     = "public, max-age=60"
)

// errFingerprintLogInternal answers an anonymous caller of the public log
// in place of an error that is not a console message.
var errFingerprintLogInternal = common.NewMessage("Internal Server Error!")

// fingerprintLogReply answers a public log request: the data in the
// project envelope with the cache policy while the log is public, or the
// error. An error is never cached. While the log is public, an anonymous
// caller only sees the console message of an error: any other error (a
// database, decode or signer failure, whose text can name hosts, tables or
// paths) is logged and answered as errFingerprintLogInternal.
func fingerprintLogReply(c *gin.Context, cache string, data any, err error) {
	public := c.GetBool(middleware.FingerprintPublicLogContextKey)
	if err != nil {
		if public {
			c.Header("Cache-Control", "no-store")
			var message *common.Message
			if !errors.As(err, &message) {
				common.SysError(common.LogText("fingerprint public log %s failed: %v", c.FullPath(), err))
				message = errFingerprintLogInternal
			}
			err = message
		}
		common.ApiError(c, err)
		return
	}
	if public {
		middleware.AllowSharedCache(c, cache)
	}
	common.ApiSuccess(c, data)
}

// fingerprintLogInvalid refuses a public log request whose parameters do
// not parse; like every error it is never cached.
func fingerprintLogInvalid(c *gin.Context) {
	fingerprintLogReply(c, "", nil, common.NewMessage("Invalid parameters"))
}

// fingerprintLogInt parses the optional integer query parameter name:
// fallback when it is absent, false when it is not an integer.
func fingerprintLogInt(c *gin.Context, name string, fallback int64) (int64, bool) {
	text := c.Query(name)
	if text == "" {
		return fallback, true
	}
	value, err := strconv.ParseInt(text, 10, 64)
	return value, err == nil
}

// fingerprintLogInts parses the integer query parameters names (0 when
// absent), answering "Invalid parameters" itself when one is not an
// integer.
func fingerprintLogInts(c *gin.Context, names ...string) ([]int64, bool) {
	values := make([]int64, len(names))
	for i, name := range names {
		value, ok := fingerprintLogInt(c, name, 0)
		if !ok {
			fingerprintLogInvalid(c)
			return nil, false
		}
		values[i] = value
	}
	return values, true
}

// fingerprintLogPathInt parses the integer path parameter name, answering
// "Invalid parameters" itself when it is not one.
func fingerprintLogPathInt(c *gin.Context, name string) (int64, bool) {
	value, err := strconv.ParseInt(c.Param(name), 10, 64)
	if err != nil {
		fingerprintLogInvalid(c)
		return 0, false
	}
	return value, true
}

// ---------------------------------------------------------------------------
// Public read endpoints (/api/fingerprints/log)
// ---------------------------------------------------------------------------

// GetFingerprintLogCheckpoint answers the latest signed checkpoint.
func GetFingerprintLogCheckpoint(c *gin.Context) {
	view, err := fingerprint.GetLogCheckpoint()
	fingerprintLogReply(c, fingerprintLogCacheShort, view, err)
}

// ListFingerprintLogCheckpoints lists the checkpoints of trees larger than
// after_size, smallest first (?after_size=&limit=, limit at most 200).
func ListFingerprintLogCheckpoints(c *gin.Context) {
	params, ok := fingerprintLogInts(c, "after_size", "limit")
	if !ok {
		return
	}
	views, err := fingerprint.ListLogCheckpoints(params[0], int(min(max(params[1], 0), fingerprint.LogListMaxLimit)))
	fingerprintLogReply(c, fingerprintLogCacheShort, views, err)
}

// GetFingerprintLogCheckpointBySize answers the checkpoint of the tree of
// size :size.
func GetFingerprintLogCheckpointBySize(c *gin.Context) {
	size, ok := fingerprintLogPathInt(c, "size")
	if !ok {
		return
	}
	view, err := fingerprint.GetLogCheckpointBySize(size)
	fingerprintLogReply(c, fingerprintLogCacheImmutable, view, err)
}

// ListFingerprintLogEntries answers the entries with index in [from, to)
// (?from=&to=&type=&subject=&model=; at most 1000 indexes and 4 MiB of
// canonical JSON, next_from saying where to continue). The subject and
// model filters match exactly. Only a page of a non-empty range with an
// explicit to is immutable; without to, the page ends at the current tree
// size, so it is cached briefly like the checkpoint.
func ListFingerprintLogEntries(c *gin.Context) {
	params, ok := fingerprintLogInts(c, "from", "to")
	if !ok {
		return
	}
	q := fingerprint.LogEntriesQuery{From: params[0], To: params[1], Type: c.Query("type"), Subject: c.Query("subject"), Model: c.Query("model")}
	if len(q.Type) > fingerprintMaxLogFilterBytes || len(q.Subject) > fingerprintMaxLogFilterBytes || len(q.Model) > fingerprintMaxModelKeyBytes {
		fingerprintLogInvalid(c)
		return
	}
	cache := fingerprintLogCacheShort
	if c.Query("to") != "" && q.To > q.From {
		cache = fingerprintLogCacheImmutable
	}
	page, err := fingerprint.ListLogEntries(q)
	fingerprintLogReply(c, cache, page, err)
}

// GetFingerprintLogEntry answers the entry at :index.
func GetFingerprintLogEntry(c *gin.Context) {
	index, ok := fingerprintLogPathInt(c, "index")
	if !ok {
		return
	}
	view, err := fingerprint.GetLogEntry(index)
	fingerprintLogReply(c, fingerprintLogCacheImmutable, view, err)
}

// GetFingerprintLogInclusionProof proves entry index is in the tree of size
// size (?index=&size=).
func GetFingerprintLogInclusionProof(c *gin.Context) {
	params, ok := fingerprintLogInts(c, "index", "size")
	if !ok {
		return
	}
	proof, err := fingerprint.GetInclusionProof(params[0], params[1])
	fingerprintLogReply(c, fingerprintLogCacheImmutable, proof, err)
}

// GetFingerprintLogConsistencyProof proves the tree of size new extends
// the tree of size old (?old=&new=).
func GetFingerprintLogConsistencyProof(c *gin.Context) {
	params, ok := fingerprintLogInts(c, "old", "new")
	if !ok {
		return
	}
	proof, err := fingerprint.GetConsistencyProof(params[0], params[1])
	fingerprintLogReply(c, fingerprintLogCacheImmutable, proof, err)
}

// ListFingerprintLogAnchors lists the anchors of the checkpoints from
// from_size on, or of checkpoint_size alone (?from_size=&checkpoint_size=
// &limit=, limit at most 200), without their request bodies or errors.
func ListFingerprintLogAnchors(c *gin.Context) {
	params, ok := fingerprintLogInts(c, "from_size", "checkpoint_size", "limit")
	if !ok {
		return
	}
	views, err := fingerprint.ListLogAnchors(params[0], params[1], int(min(max(params[2], 0), fingerprint.LogListMaxLimit)))
	fingerprintLogReply(c, fingerprintLogCacheShort, views, err)
}

// GetFingerprintLogAnchorOTS downloads the detached OpenTimestamps proof of
// anchor :id (a .ots file). A proof is upgraded as calendars confirm it, so
// it is cached briefly only.
func GetFingerprintLogAnchorOTS(c *gin.Context) {
	id, ok := fingerprintLogPathInt(c, "id")
	if !ok {
		return
	}
	file, err := fingerprint.LogAnchorOTSFile(id)
	if err != nil {
		fingerprintLogReply(c, "", nil, err)
		return
	}
	if c.GetBool(middleware.FingerprintPublicLogContextKey) {
		middleware.AllowSharedCache(c, fingerprintLogCacheShort)
	}
	c.Header("Content-Disposition", `attachment; filename="fp-anchor-`+strconv.FormatInt(id, 10)+`.ots"`)
	c.Data(http.StatusOK, "application/octet-stream", file)
}

// GetFingerprintLogPubKeys answers the log's public keys with the log
// index ranges over which they were listed.
func GetFingerprintLogPubKeys(c *gin.Context) {
	keys, err := fingerprint.GetLogPubKeys()
	fingerprintLogReply(c, fingerprintLogCacheShort, keys, err)
}

// ---------------------------------------------------------------------------
// Log administration (/api/fingerprints/admin)
// ---------------------------------------------------------------------------

// GetFingerprintLogStatus answers the log, its checkpoint, the configured
// keys (public forms only), the anchors by kind and status, and the recent
// root notices about them.
func GetFingerprintLogStatus(c *gin.Context) {
	status, err := fingerprint.GetLogStatus()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, status)
}

// InitFingerprintLog creates the transparency log (genesis, dt §4.3) and
// queues the checkpoint, anchor and batch lifecycle tasks. Root browser
// session only: genesis cannot be undone.
func InitFingerprintLog(c *gin.Context) {
	result, err := initFingerprintLog(c.Request.Context())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, result)
}

// QueueFingerprintLogCheckpoint queues the checkpoint task now.
func QueueFingerprintLogCheckpoint(c *gin.Context) {
	queueFingerprintLogTask(c, model.SystemTaskTypeFingerprintLogCheckpoint)
}

// QueueFingerprintLogAnchor queues the anchor task now.
func QueueFingerprintLogAnchor(c *gin.Context) {
	queueFingerprintLogTask(c, model.SystemTaskTypeFingerprintLogAnchor)
}

// QueueFingerprintBatchLifecycle queues the batch lifecycle task now.
func QueueFingerprintBatchLifecycle(c *gin.Context) {
	queueFingerprintLogTask(c, model.SystemTaskTypeFingerprintBatchLifecycle)
}

// queueFingerprintLogTask queues the log task taskType once the log exists;
// a task of the type that is already queued or running is answered
// instead (created false).
func queueFingerprintLogTask(c *gin.Context, taskType string) {
	initialized, err := fingerprint.LogInitialized()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !initialized {
		common.ApiError(c, fingerprint.ErrLogNotInitialized)
		return
	}
	task, created, err := service.EnqueueSystemTask(taskType, nil)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"task_id": task.TaskID, "status": task.Status, "created": created})
}

// fingerprintLogKeysRequest is the body of POST /log/keys.
type fingerprintLogKeysRequest struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// ChangeFingerprintLogKeys appends a keys entry (dt §5.4): add_log_key,
// retire_log_key or set_anchor_key, with reason "", scheduled or
// compromise. Root browser session only, because it changes what
// verifiers trust; the change is recorded as the operation audit action
// fingerprint.log_keys with the public id of the key, never key material.
func ChangeFingerprintLogKeys(c *gin.Context) {
	var req fingerprintLogKeysRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	change, err := fingerprint.ChangeLogKeys(c.Request.Context(), req.Action, req.Reason)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	keyID := ""
	if req.Action == "set_anchor_key" {
		if n := len(change.AnchorKeyIDs); n > 0 {
			keyID = change.AnchorKeyIDs[n-1]
		}
	} else if signer, err := fingerprint.LoadLogSigner(false); err == nil && signer != nil {
		// A vkey is name+hash+key; its 8 hex digits name the key publicly.
		if parts := strings.Split(signer.VKey, "+"); len(parts) == 3 {
			keyID = parts[1]
		}
	}
	recordManageAudit(c, "fingerprint.log_keys", map[string]any{"action": req.Action, "key_id": keyID})
	common.ApiSuccess(c, change)
}

// fingerprintAnnotationRequest is the body of POST /log/annotations; the
// target is required.
type fingerprintAnnotationRequest struct {
	TargetLogIndex *int64 `json:"target_log_index"`
	Note           string `json:"note"`
}

// AddFingerprintLogAnnotation appends an annotation about an entry, after
// the public-note check. The target must be named: a permanent public note
// never defaults to the genesis entry.
func AddFingerprintLogAnnotation(c *gin.Context) {
	var req fingerprintAnnotationRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if req.TargetLogIndex == nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	entry, err := fingerprint.AppendAnnotation(c.Request.Context(), *req.TargetLogIndex, req.Note)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, entry)
}

// DiscardFingerprintBatch moves the draft probe batch :batch_id to
// discarded (dt §8.1). A draft was never public, so nothing is logged.
func DiscardFingerprintBatch(c *gin.Context) {
	batchID, ok := fingerprintBatchID(c)
	if !ok {
		return
	}
	discarded, err := model.DiscardFpDraftBatch(model.DB, batchID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !discarded {
		common.ApiErrorT(c, "Probe batch {{batch_id}} is not a draft", map[string]any{"batch_id": batchID})
		return
	}
	common.ApiSuccess(c, gin.H{"batch_id": batchID, "status": model.FpBatchStatusDiscarded})
}

// fingerprintMaxManifestBytes bounds the scenario manifest of a bundle.
const fingerprintMaxManifestBytes = 64 << 10

// GetFingerprintEvalBundle downloads the lab evidence bundle of a model and
// method version (?model=&method_version=&checkpoint_size=&manifest=, dt
// §3.10.3; manifest is the unpadded base64url of the exact text of the
// scenario manifest registered on the method entry) as
// fp-eval-bundle-<sha256[:12]>.json, with its full SHA-256 in
// X-Fingerprint-Bundle-Sha256.
func GetFingerprintEvalBundle(c *gin.Context) {
	spec := fingerprint.EvalBundleSpec{Model: c.Query("model"), MethodVersion: c.Query("method_version")}
	size, ok := fingerprintLogInt(c, "checkpoint_size", 0)
	if !ok || size < 0 || spec.Model == "" || spec.MethodVersion == "" || len(spec.Model) > fingerprintMaxModelKeyBytes || len(spec.MethodVersion) > 32 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	spec.CheckpointSize = size
	// The scenario manifest the bundle carries, as unpadded base64url of its
	// exact text (?manifest=).
	manifest, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(c.Query("manifest"), "="))
	if err != nil || len(manifest) == 0 || len(manifest) > fingerprintMaxManifestBytes {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	spec.Manifest = string(manifest)
	body, err := fingerprint.BuildEvalBundle(c.Request.Context(), spec)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	c.Header("Cache-Control", "private, no-store")
	c.Header("Content-Disposition", `attachment; filename="fp-eval-bundle-`+digest[:12]+`.json"`)
	c.Header("X-Fingerprint-Bundle-Sha256", digest)
	c.Data(http.StatusOK, "application/json", body)
}

// ImportFingerprintEvalBundle imports a lab evidence bundle (the request
// body, at most fingerprint.EvalBundleMaxBytes) as eval entries (dt
// §3.10.4). Root browser session only: the entries are permanent and
// public.
func ImportFingerprintEvalBundle(c *gin.Context) {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, fingerprint.EvalBundleMaxBytes+1))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		common.ApiErrorT(c, "The evaluation bundle is too large")
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	result, err := fingerprint.ImportEvalBundle(c.Request.Context(), body)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, result)
}
