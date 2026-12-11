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
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"

	"gorm.io/gorm"
)

// Deps are the capabilities this package needs from its host. The package
// must not import the service or controller packages (the passive observer
// of later phases is called from service), so the controller injects them
// once at startup with Configure; a lab harness or a test injects its own.
type Deps struct {
	// HTTPClient sends every upstream request of the package. Production
	// passes the strict SSRF-protected client; the package never builds a
	// client of its own, so whatever is injected here is what is used.
	HTTPClient *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Seed is the root of every pseudo-random stream (question order,
	// resampling, calibration), so that a run is reproducible. Derive
	// streams with Deps.NewRand rather than using Seed directly. Zero is a
	// valid seed: streams still differ between runs because callers label
	// them with the run id.
	Seed uint64
	// NewExecutor builds the executor of a reference; nil means
	// NewReferenceExecutor with HTTPClient.
	NewExecutor func(ref *model.FpReference) (ProbeExecutor, error)
	// NewChannelExecutor builds the executor of the channel diagnosis path,
	// which sends probes through one channel's relay adaptor; nil means a
	// builder that refuses with "Channel probing is not configured".
	NewChannelExecutor func(channelID int) (ProbeExecutor, error)
	// ChannelCandidates lists the channels a channel diagnosis of a model
	// may probe (dr §12.1): the enabled channels that serve publicModel (or
	// its routing name) to the groups group can use, never a channel of the
	// reference group. nil means channel diagnosis is not configured.
	ChannelCandidates func(group, publicModel string) ([]ChannelCandidate, error)
	// ChannelCandidatesMany is ChannelCandidates of several public names of
	// one group, in a number of statements that does not grow with the
	// names (the quick-check estimate and the one-click proposal list many
	// names at once). nil means ChannelCandidates once per name.
	ChannelCandidatesMany func(group string, publicModels []string) (map[string][]ChannelCandidate, error)
	// NewE2EClient builds the origin-locked HTTP client of one end-to-end
	// run; nil means end-to-end audits are not configured. Production code
	// never builds an end-to-end client any other way.
	NewE2EClient func(target E2ETarget) (*http.Client, error)
	// E2ELabOrigin is FINGERPRINT_E2E_LAB_ORIGIN as read at startup, ""
	// outside a lab. When set, every end-to-end run goes there with the lab
	// network policy and ignores the public base URL setting.
	E2ELabOrigin string
	// AuditGroupCheck validates the user group and token group of an audit
	// account: an existing group that can neither be nor use the reference
	// group. It runs when an account is provisioned and at every executor
	// build; together with CheckReferenceChannelGroups it keeps audit
	// traffic off reference channels. nil refuses every audit account.
	AuditGroupCheck func(userGroup, tokenGroup string) error
	// NotifyRoot sends a notice of type notifyType to root users only and
	// returns how many notices were sent. Only the package's notice path
	// calls it, and it marks a notice as delivered only when the count is
	// above zero.
	NotifyRoot func(notifyType string, render func(lang string) (subject, content string)) int
	// Fillers supplies the unscored filler requests of an audit (spec
	// §7.1): CorpusFillers in production. nil sends none, as filler_source
	// none does.
	Fillers FillerSource
	// UsableGroups lists the groups a user group can call, "auto" expanded
	// to its auto groups, the reference group left out (the expansion of
	// ChannelCandidates). nil means only the group itself.
	UsableGroups func(group string) []string
	// SitePrice is what the site charges for one request of a model name
	// by a user of userGroup through a token of tokenGroup ("" for the
	// user's group, "auto" for its auto groups): the public price list and
	// the group ratio, read from memory. An estimate for quick checks,
	// never billing. nil means the price is unknown.
	SitePrice func(name, userGroup, tokenGroup string) (SitePrice, error)
}

// Price bases of a SitePrice.
const (
	SitePricePerCall = "per_call"
	SitePriceTokens  = "tokens"
	SitePriceUnknown = "unknown"
)

// SitePrice is the site's own price of a model name for a group: per call,
// or per million input and output tokens, or unknown (a billing expression,
// a plugin variant, or a name without a price).
type SitePrice struct {
	Basis      string  `json:"price_basis"`
	PerCallUSD float64 `json:"per_call_usd"`
	InputPerM  float64 `json:"input_per_m"`
	OutputPerM float64 `json:"output_per_m"`
}

// usableGroups is Deps.UsableGroups, or the group alone without one.
func (d Deps) usableGroups(group string) []string {
	if d.UsableGroups == nil {
		return []string{group}
	}
	return d.UsableGroups(group)
}

// sitePrice is Deps.SitePrice for a name checked in group with the audit
// account of that group (nil: the default token group), or unknown without
// a SitePrice. A price that books 0 USD (a free model, a group ratio of 0)
// is unknown too: the checks still cost the operator the upstream's
// price, so the token cap bounds them, and daily checks skip them.
func (d Deps) sitePrice(name, group string, account *model.FpAuditAccount) (SitePrice, error) {
	unknown := SitePrice{Basis: SitePriceUnknown}
	if d.SitePrice == nil {
		return unknown, nil
	}
	tokenGroup := DefaultAuditTokenGroup()
	if account != nil {
		tokenGroup = account.TokenGroup
	}
	price, err := d.SitePrice(name, group, tokenGroup)
	if err != nil {
		return price, err
	}
	switch price.Basis {
	case SitePricePerCall:
		if !(price.PerCallUSD > 0) {
			return unknown, nil
		}
	case SitePriceTokens:
		if !(price.InputPerM > 0) && !(price.OutputPerM > 0) {
			return unknown, nil
		}
	}
	return price, nil
}

// channelCandidatesOf is Deps.ChannelCandidatesMany, or ChannelCandidates
// once per name without it (an empty map without either).
func (d Deps) channelCandidatesOf(group string, names []string) (map[string][]ChannelCandidate, error) {
	if d.ChannelCandidatesMany != nil {
		return d.ChannelCandidatesMany(group, names)
	}
	out := make(map[string][]ChannelCandidate, len(names))
	if d.ChannelCandidates == nil {
		return out, nil
	}
	for _, name := range names {
		list, err := d.ChannelCandidates(group, name)
		if err != nil {
			return nil, err
		}
		out[name] = list
	}
	return out, nil
}

// ChannelCandidate is a channel a channel diagnosis may probe, with the
// routing order of its ability: priority, then weight.
type ChannelCandidate struct {
	ID, Type, Priority int
	Weight             uint
}

var configuredDeps atomic.Pointer[Deps]

// Configure installs d as the package's dependencies. It is called once at
// startup; a later call replaces the previous dependencies for every run
// that starts afterwards.
func Configure(d Deps) {
	configuredDeps.Store(&d)
}

// CurrentDeps returns the configured dependencies with the defaults filled
// in: Now is never nil, NewExecutor builds a DirectExecutor through
// HTTPClient unless Configure installed another builder, and
// NewChannelExecutor refuses when none was installed.
func CurrentDeps() Deps {
	var d Deps
	if p := configuredDeps.Load(); p != nil {
		d = *p
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewExecutor == nil {
		client := d.HTTPClient
		d.NewExecutor = func(ref *model.FpReference) (ProbeExecutor, error) {
			return NewReferenceExecutor(ref, client)
		}
	}
	if d.NewChannelExecutor == nil {
		d.NewChannelExecutor = func(int) (ProbeExecutor, error) {
			return nil, common.NewMessage("Channel probing is not configured")
		}
	}
	return d
}

// NewRand returns a deterministic pseudo-random stream derived from Seed and
// labels. Distinct labels give independent streams and the same labels the
// same stream, so a run names its streams by purpose and run id (for
// example NewRand("registration", "42", "kbf_stability")) and replays
// identically. A label may contain any text: labels are length-prefixed
// before hashing, so ("ab", "c") and ("a", "bc") differ.
func (d Deps) NewRand(labels ...string) *rand.Rand {
	h := sha256.New()
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], d.Seed)
	h.Write(buf[:])
	for _, label := range labels {
		binary.BigEndian.PutUint64(buf[:], uint64(len(label)))
		h.Write(buf[:])
		h.Write([]byte(label))
	}
	return stats.NewSeededRand(binary.BigEndian.Uint64(h.Sum(nil)))
}

// errHTTPClientMissing reports a package used before Configure gave it an
// HTTP client.
var errHTTPClientMissing = common.NewMessage("The fingerprint HTTP client is not configured")

// NewReferenceExecutor builds the executor of a reference source: a
// DirectExecutor that sends through client (see ReferenceDirectConfig for
// where the source and its key come from). It does not check ref.Enabled;
// the caller decides which references may run.
func NewReferenceExecutor(ref *model.FpReference, client *http.Client) (ProbeExecutor, error) {
	if client == nil {
		return nil, errHTTPClientMissing
	}
	cfg, err := ReferenceDirectConfig(ref)
	if err != nil {
		return nil, err
	}
	executor, err := NewDirectExecutor(cfg, client)
	if err != nil {
		return nil, err
	}
	return executor, nil
}

// ReferenceDirectConfig returns the validated direct configuration of a
// reference, with its API key in memory only.
//
// Vendor, SourceType and ProviderOnly always come from the row. A
// reference with ChannelId 0 carries its own source: BaseURL from the row
// and the key sealed in APIKeyEnc, or, without one, the vendor key of its
// source (VendorKey); with neither it is refused with
// ErrVendorKeyMissingKey. A reference with ChannelId > 0 takes the
// key and base URL from that channel instead: the first enabled key of the
// channel, read without touching the channel's key rotation (no database
// write), and the channel's base URL, which must still be the official or
// router host of the reference's source type. A disabled channel is
// refused, because disabling a channel is how an administrator stops it
// from being used.
func ReferenceDirectConfig(ref *model.FpReference) (DirectConfig, error) {
	if ref == nil {
		return DirectConfig{}, errors.New("fingerprint: nil reference")
	}
	providers, err := ref.GetProviderOnly()
	if err != nil {
		return DirectConfig{}, common.NewMessage("The provider list of reference {{id}} is not valid JSON",
			map[string]any{"id": ref.Id})
	}
	cfg := DirectConfig{
		SourceType:   ref.SourceType,
		Vendor:       ref.Vendor,
		BaseURL:      strings.TrimSpace(ref.BaseURL),
		ProviderOnly: providers,
	}
	if ref.ChannelId > 0 {
		channel, err := model.GetChannelById(ref.ChannelId, true)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return DirectConfig{}, common.NewMessage("Reference channel {{id}} was not found",
					map[string]any{"id": ref.ChannelId})
			}
			return DirectConfig{}, err
		}
		if channel.Status != common.ChannelStatusEnabled {
			return DirectConfig{}, common.NewMessage("Reference channel {{id}} is disabled",
				map[string]any{"id": ref.ChannelId})
		}
		keys, enabled := channel.EnabledMultiKeys()
		if len(enabled) > 0 {
			cfg.APIKey = strings.TrimSpace(keys[enabled[0]])
		}
		if cfg.APIKey == "" {
			return DirectConfig{}, common.NewMessage("Reference channel {{id}} has no enabled key",
				map[string]any{"id": ref.ChannelId})
		}
		// A channel's base URL may carry the API prefix ("https://openrouter.ai/api"
		// is the router channel's default). The executor appends the API paths
		// itself and needs only the origin, which ValidateDirectConfig checks.
		base := strings.TrimRight(strings.TrimSpace(channel.GetBaseURL()), "/")
		for _, prefix := range []string{"/api/v1", "/api", "/v1beta", "/v1"} {
			if origin, ok := strings.CutSuffix(base, prefix); ok {
				base = origin
				break
			}
		}
		cfg.BaseURL = base
	} else if strings.TrimSpace(ref.APIKeyEnc) == "" {
		// No key of its own: the vendor key of its source (root's one key
		// per source), opened for this build only.
		key, err := VendorKeyFor(ref.SourceType, ref.Vendor)
		if err != nil {
			return DirectConfig{}, err
		}
		cfg.APIKey = key
	} else {
		key, err := Open(ref.APIKeyEnc)
		if err != nil {
			return DirectConfig{}, err
		}
		cfg.APIKey = string(key)
	}
	if err := ValidateDirectConfig(cfg); err != nil {
		return DirectConfig{}, err
	}
	return cfg, nil
}
