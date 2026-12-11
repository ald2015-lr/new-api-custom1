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
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// Vendor keys (root's one key per reference source). They are stored sealed
// with the data key (fp_vendor_keys) and never leave the server: a list view
// carries a hint of the last four characters only, operation audits carry
// the source only, and the plaintext lives in memory for one executor build
// or one check. A direct reference without a key of its own uses the key of
// its source (ReferenceDirectConfig). Controls follow OWASP ASVS 5.0.0 (V13
// secret management, V16 security logging) and the OWASP Secrets
// Management Cheat Sheet: encryption at rest, no plaintext in logs or
// responses, keys sent only in request headers to the fixed vendor hosts.

const (
	vendorKeyMinBytes     = 8
	vendorKeyMaxBytes     = 1024
	vendorKeyCheckTimeout = 10 * time.Second
)

// Statuses of a vendor key check (FpVendorKey.LastCheckStatus).
const (
	VendorKeyCheckOK           = "ok"
	VendorKeyCheckUnauthorized = "unauthorized"
	VendorKeyCheckUnreachable  = "unreachable"
	VendorKeyCheckError        = "error"
)

var (
	errVendorKeyInvalid = common.NewMessage("The API key must be 8 to 1024 characters without spaces")
	// ErrVendorKeyMissingKey is the key of the refusal of a reference with
	// neither a key of its own nor a vendor key ("source" parameter).
	ErrVendorKeyMissingKey = common.NewMessage("No API key for {{source}}: add one under Vendor keys")
)

// VendorKeySourceValid reports whether source is a vendor key source.
func VendorKeySourceValid(source string) bool {
	return slices.Contains(model.FpVendorSources, source)
}

// VendorKeySource is the vendor key source of a reference: openrouter for
// an OpenRouter reference of any vendor, the vendor for an official one.
func VendorKeySource(ref *model.FpReference) string {
	return VendorKeySourceOf(ref.SourceType, ref.Vendor)
}

// VendorKeySourceOf is VendorKeySource of a source type and vendor.
func VendorKeySourceOf(sourceType, vendor string) string {
	if sourceType == SourceTypeOpenRouter {
		return model.FpVendorSourceOpenRouter
	}
	return vendor
}

// VendorKey opens the stored key of source. ok is false when none is
// stored. The plaintext is never cached: every executor build or check
// reads the row, so a key replaced on one node is used by every node from
// its next run.
func VendorKey(source string) (key string, ok bool, err error) {
	row, err := model.GetFpVendorKey(source)
	if err != nil || row == nil {
		return "", false, err
	}
	plain, err := Open(row.KeyEnc)
	if err != nil {
		return "", true, err
	}
	return string(plain), true, nil
}

// vendorKeyHint is "…" and the last four characters of key.
func vendorKeyHint(key string) string {
	runes := []rune(key)
	return "…" + string(runes[max(len(runes)-4, 0):])
}

// ValidateVendorKeyText checks a key as entered: 8 to 1024 bytes after
// trimming, no whitespace or control characters.
func ValidateVendorKeyText(key string) error {
	if len(key) < vendorKeyMinBytes || len(key) > vendorKeyMaxBytes || !utf8.ValidString(key) ||
		strings.ContainsFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return errVendorKeyInvalid
	}
	return nil
}

// SetVendorKey seals and stores the key of source for root user userID.
func SetVendorKey(source, key string, userID int) (*model.FpVendorKey, error) {
	if !VendorKeySourceValid(source) {
		return nil, common.NewMessage("Unknown key source {{source}}", map[string]any{"source": source})
	}
	key = strings.TrimSpace(key)
	if err := ValidateVendorKeyText(key); err != nil {
		return nil, err
	}
	if _, err := DataKey(); err != nil {
		return nil, err
	}
	sealed, err := Seal([]byte(key))
	if err != nil {
		return nil, err
	}
	row := &model.FpVendorKey{Source: source, KeyEnc: sealed, KeyHint: vendorKeyHint(key), UpdatedBy: userID}
	if err := model.SaveFpVendorKey(row); err != nil {
		return nil, err
	}
	return row, nil
}

// VendorKeyView is a vendor key as the console sees it: never the key.
type VendorKeyView struct {
	Source          string `json:"source"`
	Configured      bool   `json:"configured"`
	Readable        *bool  `json:"readable,omitempty"`
	KeyHint         string `json:"key_hint"`
	UpdatedAt       int64  `json:"updated_at"`
	LastCheckAt     int64  `json:"last_check_at"`
	LastCheckStatus string `json:"last_check_status"`
	ReferencesUsing int64  `json:"references_using"`
}

// ListVendorKeyViews returns one view per source in FpVendorSources order
// (two statements). Readable says whether this node's data key opens the
// stored key; the plaintext is dropped at once.
func ListVendorKeyViews() ([]VendorKeyView, error) {
	rows, err := model.ListFpVendorKeys()
	if err != nil {
		return nil, err
	}
	slots, err := model.ListFpReferencesWithoutOwnKey()
	if err != nil {
		return nil, err
	}
	using := map[string]int64{}
	for _, slot := range slots {
		using[VendorKeySourceOf(slot.SourceType, slot.Vendor)]++
	}
	views := make([]VendorKeyView, 0, len(model.FpVendorSources))
	for _, source := range model.FpVendorSources {
		view := VendorKeyView{Source: source, ReferencesUsing: using[source]}
		if i := slices.IndexFunc(rows, func(r model.FpVendorKey) bool { return r.Source == source }); i >= 0 {
			row := rows[i]
			_, openErr := Open(row.KeyEnc)
			readable := openErr == nil
			view.Configured, view.Readable, view.KeyHint = true, &readable, row.KeyHint
			view.UpdatedAt, view.LastCheckAt, view.LastCheckStatus = row.UpdatedAt, row.LastCheckAt, row.LastCheckStatus
		}
		views = append(views, view)
	}
	return views, nil
}

// VendorKeysReadable reports whether every stored vendor key opens with this
// node's data key (true when none is stored).
func VendorKeysReadable(views []VendorKeyView) bool {
	for _, v := range views {
		if v.Readable != nil && !*v.Readable {
			return false
		}
	}
	return true
}

// vendorKeyCheckRequest is the free metadata call that checks the key of a
// source: the key goes only in a header, never in the URL.
func vendorKeyCheckRequest(ctx context.Context, source, key string) (*http.Request, error) {
	var url string
	header := http.Header{}
	switch source {
	case model.FpVendorSourceOpenRouter:
		url = "https://" + openRouterHost + "/api/v1/key"
		header.Set("Authorization", "Bearer "+key)
	case model.FpVendorSourceOpenAI:
		url = "https://" + officialHosts[VendorOpenAI] + "/v1/models"
		header.Set("Authorization", "Bearer "+key)
	case model.FpVendorSourceAnthropic:
		url = "https://" + officialHosts[VendorAnthropic] + "/v1/models"
		header.Set("x-api-key", key)
		header.Set("anthropic-version", "2023-06-01")
	case model.FpVendorSourceGoogle:
		url = "https://" + officialHosts[VendorGoogle] + "/v1beta/models"
		header.Set("x-goog-api-key", key)
	default:
		return nil, common.NewMessage("Unknown key source {{source}}", map[string]any{"source": source})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header = header
	return req, nil
}

// VendorKeyCheckResult is the outcome of CheckVendorKey: the stored status
// and the HTTP status (0 when no answer came).
type VendorKeyCheckResult struct {
	Status     string
	HTTPStatus int
}

// CheckVendorKey calls the source's free metadata endpoint with the stored
// key through Deps.HTTPClient (10 s) and stores the status. Only the status
// code is read; the body is drained, never stored or logged. A source
// without a key is refused with ErrVendorKeyMissingKey.
func CheckVendorKey(ctx context.Context, source string) (VendorKeyCheckResult, error) {
	if !VendorKeySourceValid(source) {
		return VendorKeyCheckResult{}, common.NewMessage("Unknown key source {{source}}", map[string]any{"source": source})
	}
	key, ok, err := VendorKey(source)
	if err != nil {
		return VendorKeyCheckResult{}, err
	}
	if !ok {
		return VendorKeyCheckResult{}, common.NewMessage(ErrVendorKeyMissingKey.Key, map[string]any{"source": source})
	}
	client := CurrentDeps().HTTPClient
	if client == nil {
		return VendorKeyCheckResult{}, errHTTPClientMissing
	}
	ctx, cancel := context.WithTimeout(ctx, vendorKeyCheckTimeout)
	defer cancel()
	req, err := vendorKeyCheckRequest(ctx, source, key)
	if err != nil {
		return VendorKeyCheckResult{}, err
	}
	result := VendorKeyCheckResult{}
	resp, err := client.Do(req)
	switch {
	case err != nil:
		result.Status = VendorKeyCheckUnreachable
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		result.HTTPStatus = resp.StatusCode
		switch {
		case resp.StatusCode == http.StatusOK:
			result.Status = VendorKeyCheckOK
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			result.Status = VendorKeyCheckUnauthorized
		default:
			result.Status = VendorKeyCheckError
		}
	}
	if err := model.UpdateFpVendorKeyCheck(source, result.Status, CurrentDeps().Now().Unix()); err != nil {
		return result, err
	}
	return result, nil
}

// VendorKeyFor returns the vendor key a direct reference of sourceType and
// vendor without its own key uses, or the refusal naming the source.
func VendorKeyFor(sourceType, vendor string) (string, error) {
	source := VendorKeySourceOf(sourceType, vendor)
	key, ok, err := VendorKey(source)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", common.NewMessage(ErrVendorKeyMissingKey.Key, map[string]any{"source": source})
	}
	return key, nil
}

// ReferenceKeySource says where a reference's key comes from: "own" (its
// sealed key), "channel", "vendor" (no own key but the vendor key of its
// source is stored) or "none". stored lists the sources that have a vendor
// key.
func ReferenceKeySource(ref *model.FpReference, stored map[string]bool) string {
	switch {
	case ref.ChannelId > 0:
		return "channel"
	case strings.TrimSpace(ref.APIKeyEnc) != "":
		return "own"
	case stored[VendorKeySource(ref)]:
		return "vendor"
	}
	return "none"
}

// StoredVendorKeySources returns the sources that have a stored key (one
// statement).
func StoredVendorKeySources() (map[string]bool, error) {
	rows, err := model.ListFpVendorKeys()
	if err != nil {
		return nil, err
	}
	stored := make(map[string]bool, len(rows))
	for _, row := range rows {
		stored[row.Source] = true
	}
	return stored, nil
}
