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
package probe

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// DisguiseProbePlaceholder marks where a probe goes in DisguiseTemplate.Body.
const DisguiseProbePlaceholder = "{{PROBE}}"

// DisguiseTemplate is a natural-looking carrier task with room for one probe
// (spec §7.7). Phase-0 report §7 found that only one probe per request,
// phrased naturally, inside a long genuine task, with connecting phrases
// rotated per batch, kept KBF and FC probes unrecognizable; templates are
// therefore single-probe and the connector comes from a DisguisePhrasePool.
type DisguiseTemplate struct {
	ID    string `json:"id"`
	Lang  string `json:"lang"`  // language of the carrier, e.g. "en" or "zh"
	Layer string `json:"layer"` // probe layer the carrier suits, e.g. "kbf" or "fc"
	Body  string `json:"body"`  // contains DisguiseProbePlaceholder exactly once
}

// DisguisePhrasePool is a batch-rotated pool of the phrases around an inline
// probe: Connectors introduce a probe ("Also, ", "One more thing: ") and
// Leads introduce a quoted string ("the line reads: "). Phase-0 report §7:
// a fixed connector is itself a recognizable feature, so pools rotate with
// the batches and are committed and revealed with them.
type DisguisePhrasePool struct {
	ID         string   `json:"id"`
	Lang       string   `json:"lang"`
	Connectors []string `json:"connectors"`
	Leads      []string `json:"leads"`
}

// RenderDisguise puts connector and probe, in that order and verbatim, in
// place of the template's placeholder. Connectors carry their own spacing
// (" Also, " in English, "另外，" in Chinese). It fails when the body does
// not contain the placeholder exactly once or the probe is empty.
func RenderDisguise(t DisguiseTemplate, probe, connector string) (string, error) {
	if strings.Count(t.Body, DisguiseProbePlaceholder) != 1 {
		return "", common.NewMessage("Disguise template {{id}} must contain the probe placeholder exactly once", map[string]any{"id": t.ID})
	}
	if probe == "" {
		return "", common.NewMessage("The probe text is empty")
	}
	before, after, _ := strings.Cut(t.Body, DisguiseProbePlaceholder)
	return before + connector + probe + after, nil
}
