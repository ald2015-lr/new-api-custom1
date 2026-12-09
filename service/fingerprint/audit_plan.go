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
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
)

// The plan of an audit run (dr §6.4-§6.5, §7.7): its public seed, the
// planned request rows with their due times, and the hash that commits to
// them. Everything here is pure; the run start persists the rows.

// LayerFiller is the layer of an unscored filler request (fp_run_requests
// only; fillers never produce probe results).
const LayerFiller = "filler"

// FillersNoneConfigured is what a run records about fillers while no filler
// source exists (pending operator decision 1).
const FillersNoneConfigured = "none_configured"

// kbfGapMaxDraws bounds the redraws of the two times of one KBF item.
const kbfGapMaxDraws = 10000

// AuditSeed is the public seed of an audit, fixed before any answer: the
// first 8 bytes, big-endian, of SHA-256 over the seed domain, the run id
// (8 bytes, big-endian), "|", the committed Merkle roots of the run's
// batches sorted and joined by ",", "|" and the window start (8 bytes,
// big-endian). The method's audit.seed text states the same derivation.
func AuditSeed(runID int64, batchRoots []string, windowStart int64) uint64 {
	roots := slices.Clone(batchRoots)
	slices.Sort(roots)
	h := sha256.New()
	var buf [8]byte
	h.Write([]byte(auditSeedDomain))
	binary.BigEndian.PutUint64(buf[:], uint64(runID))
	h.Write(buf[:])
	h.Write([]byte("|" + strings.Join(roots, ",") + "|"))
	binary.BigEndian.PutUint64(buf[:], uint64(windowStart))
	h.Write(buf[:])
	return binary.BigEndian.Uint64(h.Sum(nil)[:8])
}

// AuditStream is the pseudo-random stream of one statistical use of an
// audit seed: label names the use ("lineup" with the turn's index for
// LINEUP ties and jitter, "mix" with index 0 for the mix bootstrap).
func AuditStream(seed uint64, label string, index int) *rand.Rand {
	h := sha256.New()
	var buf [8]byte
	h.Write([]byte(auditStreamDomain))
	binary.BigEndian.PutUint64(buf[:], seed)
	h.Write(buf[:])
	h.Write([]byte("|" + label + "|"))
	binary.BigEndian.PutUint64(buf[:], uint64(int64(index)))
	h.Write(buf[:])
	return stats.NewSeededRand(binary.BigEndian.Uint64(h.Sum(nil)[:8]))
}

// FormatAuditSeed is the seed as fp_runs.seed stores it: 16 hex digits.
func FormatAuditSeed(seed uint64) string {
	return fmt.Sprintf("%016x", seed)
}

// LineupPick is one LINEUP turn of a plan: a session of the run's LINEUP
// batch and the 1-based turn whose reply is asked for (2..N).
type LineupPick struct {
	SessionID string `json:"session_id"`
	Turn      int    `json:"turn"`
}

// ProbeID is the probe id of the pick's request: "<session>#<turn>".
func (p LineupPick) ProbeID() string {
	return p.SessionID + "#" + strconv.Itoa(p.Turn)
}

// ParseLineupProbeID splits a LINEUP probe id into its pick.
func ParseLineupProbeID(probeID string) (LineupPick, error) {
	i := strings.LastIndexByte(probeID, '#')
	if i <= 0 {
		return LineupPick{}, fmt.Errorf("fingerprint: %q is not a LINEUP probe id", probeID)
	}
	turn, err := strconv.Atoi(probeID[i+1:])
	if err != nil || turn < 1 {
		return LineupPick{}, fmt.Errorf("fingerprint: %q is not a LINEUP probe id", probeID)
	}
	return LineupPick{SessionID: probeID[:i], Turn: turn}, nil
}

// PlanInput is what BuildAuditPlan places on a run's window. A nil or empty
// item list leaves its layer out.
type PlanInput struct {
	// Kind is the run kind: e2e, confirm, channel or drift.
	Kind string
	// Start is the window start (unix seconds) and Window its length in
	// seconds; 0 puts every request at Start (drift).
	Start, Window int64
	// L1Strings are the L1 string ids allowed on this path (the method's
	// strings without AuditL1Rule.ExcludeOnE2E); L1Rounds rounds of
	// AuditL1Rule.StringsPerRound strings each.
	L1Strings []string
	L1Rounds  int
	// KBFItems are the item ids of the run's KBF batch, each asked in
	// KBFRounds requests.
	KBFItems  []string
	KBFRounds int
	// FCQuestions are the question ids of the run's FC batch, each asked in
	// FCSamples fresh requests.
	FCQuestions []string
	FCSamples   int
	// Lineup are the k LINEUP turns followed by AuditLineupRule.SpareTurns
	// spares, chosen by the caller.
	Lineup []LineupPick
	// L0 adds the one compound signature check.
	L0 bool
	// Fillers is the number of filler requests: 0 while no filler source
	// exists (pending operator decision 1).
	Fillers int
	// StreamShare is AuditSchedule.StreamShare: the probability that a KBF,
	// FC, LINEUP or filler request streams. L1, L0 and drift requests never
	// stream.
	StreamShare float64
}

// BuildAuditPlan places the planned requests of a run on its window (dr
// §6.5): a fixed number per layer, each at a time drawn from r uniformly on
// its layer's part of the window, which conditional on the count is a
// Poisson process. L1 round r falls in AuditSchedule.L1Placement[r-1]; the
// KBFRounds requests of a KBF item are at least min(KBFMinGapSeconds,
// Window/4) apart and numbered by planned time; LINEUP turns fall in
// LineupPlacement and spares, conditional, in the window's last tenth; the
// L0 check falls in L0Placement. The rows are planned rows (ParentSeq 0)
// sorted by due time with Seq their rank from 1, and RunId unset. r is a
// secret source in production (crypto/rand): the plan, not the public
// seed, decides what is sent when.
func BuildAuditPlan(in PlanInput, suite AuditSuite, r stats.Rand) ([]model.FpRunRequest, error) {
	if r == nil {
		return nil, errors.New("fingerprint: an audit plan needs a random source")
	}
	if in.Window < 0 || in.Start < 0 {
		return nil, errors.New("fingerprint: an audit plan needs a start and a window of at least 0 seconds")
	}
	if in.StreamShare < 0 || in.StreamShare > 1 || math.IsNaN(in.StreamShare) {
		return nil, errors.New("fingerprint: the stream share must be in [0, 1]")
	}
	window := float64(in.Window)
	at := func(lo, hi float64) int64 {
		return in.Start + int64(math.Floor(window*(lo+(hi-lo)*r.Float64())))
	}
	streams := func() bool {
		switch {
		case in.Kind == model.FpRunKindDrift || in.StreamShare <= 0:
			return false
		case in.StreamShare >= 1:
			return true
		}
		return r.Float64() < in.StreamShare
	}
	var rows []model.FpRunRequest
	add := func(row model.FpRunRequest) {
		if row.SlotRole == "" {
			row.SlotRole = model.FpSlotRoleAudited
		}
		row.Status = model.FpRunRequestStatusPlanned
		rows = append(rows, row)
	}

	// L1: StringsPerRound distinct strings per round.
	if in.L1Rounds > 0 {
		perRound := suite.L1.StringsPerRound
		switch {
		case in.L1Rounds > len(suite.Schedule.L1Placement):
			return nil, fmt.Errorf("fingerprint: an audit has at most %d L1 rounds", len(suite.Schedule.L1Placement))
		case perRound < 1 || len(in.L1Strings) < perRound:
			return nil, fmt.Errorf("fingerprint: %d L1 strings cannot fill rounds of %d", len(in.L1Strings), perRound)
		}
		for round := 1; round <= in.L1Rounds; round++ {
			ids := slices.Clone(in.L1Strings)
			placement := suite.Schedule.L1Placement[round-1]
			for i := range perRound {
				j := i + r.IntN(len(ids)-i)
				ids[i], ids[j] = ids[j], ids[i]
				add(model.FpRunRequest{Layer: LayerL1, ProbeId: ids[i], Round: round, SampleIdx: i, DueAt: at(placement[0], placement[1])})
			}
		}
	}

	// KBF: KBFRounds requests per item, apart by the gap, numbered by time.
	if len(in.KBFItems) > 0 {
		if in.KBFRounds < 1 {
			return nil, errors.New("fingerprint: KBF items need at least one round")
		}
		gap := min(int64(suite.Schedule.KBFMinGapSeconds), in.Window/4)
		for _, id := range in.KBFItems {
			times, err := kbfTimes(in.KBFRounds, gap, func() int64 { return at(0, 1) })
			if err != nil {
				return nil, err
			}
			for i, due := range times {
				add(model.FpRunRequest{Layer: LayerKBF, ProbeId: id, Round: i + 1, DueAt: due, Stream: streams()})
			}
		}
	}

	// FC: FCSamples fresh single-turn requests per question.
	if len(in.FCQuestions) > 0 {
		if in.FCSamples < 1 {
			return nil, errors.New("fingerprint: FC questions need at least one sample")
		}
		for _, id := range in.FCQuestions {
			for sample := range in.FCSamples {
				add(model.FpRunRequest{Layer: LayerFC, ProbeId: id, SampleIdx: sample, DueAt: at(0, 1), Stream: streams()})
			}
		}
	}

	// LINEUP: k compound turns, then the conditional spares.
	if len(in.Lineup) > 0 {
		spares := suite.Lineup.SpareTurns
		if len(in.Lineup) <= spares {
			return nil, fmt.Errorf("fingerprint: %d LINEUP picks leave no turn besides the %d spares", len(in.Lineup), spares)
		}
		k := len(in.Lineup) - spares
		seen := map[string]bool{}
		for i, pick := range in.Lineup {
			if pick.SessionID == "" || pick.Turn < 2 || seen[pick.SessionID] {
				return nil, fmt.Errorf("fingerprint: LINEUP pick %d needs a session of its own and a turn from 2 on", i)
			}
			seen[pick.SessionID] = true
			row := model.FpRunRequest{Layer: LayerLineup, ProbeId: pick.ProbeID(), SampleIdx: i, Stream: streams()}
			if i < k {
				row.DueAt = at(suite.Schedule.LineupPlacement[0], suite.Schedule.LineupPlacement[1])
			} else {
				row.DueAt, row.Conditional = at(0.9, 1), true
			}
			add(row)
		}
	}

	if in.L0 {
		add(model.FpRunRequest{Layer: LayerL0, ProbeId: LayerL0, DueAt: at(suite.Schedule.L0Placement[0], suite.Schedule.L0Placement[1])})
	}

	for i := range max(in.Fillers, 0) {
		add(model.FpRunRequest{Layer: LayerFiller, SlotRole: model.FpSlotRoleFiller, SampleIdx: i, DueAt: at(0, 1), Stream: streams()})
	}

	sort.SliceStable(rows, func(i, j int) bool { return rows[i].DueAt < rows[j].DueAt })
	for i := range rows {
		rows[i].Seq = i + 1
	}
	return rows, nil
}

// kbfTimes draws n due times with draw until every two are at least gap
// apart, and returns them in increasing order (round i+1 is the i-th).
func kbfTimes(n int, gap int64, draw func() int64) ([]int64, error) {
	times := make([]int64, n)
	for range kbfGapMaxDraws {
		for i := range times {
			times[i] = draw()
		}
		sorted := slices.Clone(times)
		slices.Sort(sorted)
		ok := true
		for i := 1; i < len(sorted); i++ {
			if sorted[i]-sorted[i-1] < gap {
				ok = false
				break
			}
		}
		if ok {
			return sorted, nil
		}
	}
	return nil, fmt.Errorf("fingerprint: no placement keeps %d KBF requests %d s apart", n, gap)
}

// planHashRow is one planned row as the plan hash commits to it.
type planHashRow struct {
	Seq         int    `json:"seq"`
	Layer       string `json:"layer"`
	SlotRole    string `json:"slot_role"`
	ProbeID     string `json:"probe_id"`
	Round       int    `json:"round"`
	SampleIdx   int    `json:"sample_idx"`
	Conditional bool   `json:"conditional"`
	Stream      bool   `json:"stream"`
	DueOffset   int64  `json:"due_offset"`
}

// AuditPlanHash is the hex SHA-256 of the canonical JSON of the planned rows
// (ParentSeq 0) in Seq order, each as {seq, layer, slot_role, probe_id,
// round, sample_idx, conditional, stream, due_offset} with due_offset its
// due time minus start. It commits to the schedule without revealing it;
// child rows are not part of the plan.
func AuditPlanHash(rows []model.FpRunRequest, start int64) (string, error) {
	planned := make([]planHashRow, 0, len(rows))
	for _, row := range rows {
		if row.ParentSeq != 0 {
			continue
		}
		planned = append(planned, planHashRow{Seq: row.Seq, Layer: row.Layer, SlotRole: row.SlotRole, ProbeID: row.ProbeId,
			Round: row.Round, SampleIdx: row.SampleIdx, Conditional: row.Conditional, Stream: row.Stream, DueOffset: row.DueAt - start})
	}
	slices.SortFunc(planned, func(a, b planHashRow) int { return a.Seq - b.Seq })
	canonical, err := CanonicalJSON(planned)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// FillerSource supplies unscored filler requests (spec §7.1). None is
// configured in phase 2 (pending operator decision 1): plans then hold no
// filler and runs record FillersNoneConfigured. A filler goes through the
// run's executor with the run's profile and stream policy, is charged to the
// run's e2e budget line, carries no marker, and its answer is discarded.
type FillerSource interface {
	// Filler is one filler request for the target in protocol and the id of
	// the filler template it came from.
	Filler(ctx context.Context, target AuditedModel, protocol Protocol, r stats.Rand) (ProbeRequest, string, error)
}

// FillerCount is the number of fillers of a plan with probeSlots probe
// requests: 0 without a filler source, else round(ratio × probeSlots).
func FillerCount(source FillerSource, ratio float64, probeSlots int) int {
	if source == nil || ratio <= 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) || probeSlots <= 0 {
		return 0
	}
	return int(math.Round(ratio * float64(probeSlots)))
}
