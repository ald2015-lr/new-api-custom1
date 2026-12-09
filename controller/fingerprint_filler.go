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
	"net/http"
	"regexp"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint"

	"github.com/gin-gonic/gin"
)

// The filler corpora of the audits (/api/fingerprints/admin): the plan and
// confirmation of a generation, the list, root's spot check (browser
// session only) and the retirement. No endpoint but the spot check returns
// item text.

// fingerprintFillerCorpusID is the form of a :corpus_id path parameter.
var fingerprintFillerCorpusID = regexp.MustCompile(`^filler-[0-9a-f]{12}$`)

// fingerprintFillerPoolRequest is the body of the filler pool endpoints:
// the generation options and, to confirm, the plan hash. Options left zero
// take their defaults.
type fingerprintFillerPoolRequest struct {
	Items     int                `json:"items"`
	Languages map[string]float64 `json:"languages"`
	MaxUSD    float64            `json:"max_usd"`
	PlanHash  string             `json:"plan_hash"`
}

func (r fingerprintFillerPoolRequest) options() fingerprint.FillerPoolOptions {
	return fingerprint.FillerPoolOptions{Items: r.Items, Languages: r.Languages, MaxUSD: r.MaxUSD}
}

// PlanFingerprintFillerPool estimates the filler corpus generation of
// reference :id without calling any upstream.
func PlanFingerprintFillerPool(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req fingerprintFillerPoolRequest
	present, err := decodeFingerprintRequest(c, &req)
	if err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if present["plan_hash"] {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	plan, err := fingerprint.PlanFillerPool(ref, req.options(), nil)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, plan)
}

// StartFingerprintFillerPool confirms a filler pool plan: it recomputes the
// plan from the same options, refuses on a hash mismatch, creates the
// filler_pool run and queues it on the fingerprint_register task (one
// registration at a time).
func StartFingerprintFillerPool(c *gin.Context) {
	id, ok := fingerprintPathID(c)
	if !ok {
		return
	}
	var req fingerprintFillerPoolRequest
	if _, err := decodeFingerprintRequest(c, &req); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if !fingerprintPlanHashValid(req.PlanHash) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if !fingerprintAuditsEnabled(c) {
		return
	}
	active, err := model.GetActiveSystemTask(model.SystemTaskTypeFingerprintRegister)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if active != nil {
		common.ApiError(c, errFingerprintRegistrationRunning)
		return
	}
	ref, ok := loadFingerprintReference(c, id)
	if !ok {
		return
	}
	plan, err := fingerprint.PlanFillerPool(ref, req.options(), nil)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if plan.Hash != req.PlanHash {
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("The estimate has changed, please review it again"), gin.H{"data": plan})
		return
	}
	run, err := fingerprint.NewFillerPoolRun(ref, plan)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if err := model.CreateFpRun(run); err != nil {
		common.ApiError(c, err)
		return
	}
	task, ok := enqueueFingerprintRegistration(c, run, plan.Hash, fingerprint.FillerPoolRegistrationOptions(plan.MaxUSD))
	if !ok {
		return
	}
	common.ApiSuccess(c, gin.H{"run_id": run.Id, "task_id": task.TaskID, "status": task.Status, "plan": plan})
}

// ListFingerprintFillers lists the filler corpora: status, counts, items
// left, language shares and the generating reference, never item text.
func ListFingerprintFillers(c *gin.Context) {
	corpora, err := fingerprint.ListFillerCorpora()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"items": corpora})
}

// fingerprintFillerCorpus reads the :corpus_id path parameter, answering the
// request itself when it is not a corpus id.
func fingerprintFillerCorpus(c *gin.Context) (string, bool) {
	corpusID := c.Param("corpus_id")
	if !fingerprintFillerCorpusID.MatchString(corpusID) {
		common.ApiErrorT(c, "Invalid parameters")
		return "", false
	}
	return corpusID, true
}

// GetFingerprintFillerReview answers a draft filler corpus with a random
// sample of its decrypted items for root's spot check. Root browser
// session only; never cached.
func GetFingerprintFillerReview(c *gin.Context) {
	corpusID, ok := fingerprintFillerCorpus(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	review, err := fingerprint.GetFillerReview(corpusID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, review)
}

// ReviewFingerprintFiller applies root's decision on a draft filler corpus
// ({"approve": true} activates it, false discards it). Root browser session
// only.
func ReviewFingerprintFiller(c *gin.Context) {
	corpusID, ok := fingerprintFillerCorpus(c)
	if !ok {
		return
	}
	var decision struct {
		Approve bool `json:"approve"`
	}
	present, err := decodeFingerprintRequest(c, &decision)
	if err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if !present["approve"] {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	c.Header("Cache-Control", "no-store")
	if err := fingerprint.ReviewFillerCorpus(corpusID, decision.Approve, c.GetInt("id")); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"corpus_id": corpusID, "approved": decision.Approve})
}

// RetireFingerprintFiller retires an active filler corpus at once; its
// items are wiped once no unfinished run holds one unsent.
func RetireFingerprintFiller(c *gin.Context) {
	corpusID, ok := fingerprintFillerCorpus(c)
	if !ok {
		return
	}
	var empty struct{}
	if _, err := decodeFingerprintRequest(c, &empty); err != nil {
		common.ApiErrorT(c, "Invalid request parameters: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if err := fingerprint.RetireFillerCorpus(corpusID); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"corpus_id": corpusID, "status": model.FpFillerStatusRetired})
}
