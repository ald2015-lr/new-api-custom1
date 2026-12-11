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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// OriginPolicy is the network policy of an end-to-end run: how the site's
// public API origin may be reached. Every run records it.
type OriginPolicy string

const (
	// OriginPolicyPublic: https on port 443 of a DNS name that resolves to
	// public addresses only.
	OriginPolicyPublic OriginPolicy = "public"
	// OriginPolicyPrivateResolution: as public, but the name may resolve
	// inside the operator's network (e2e_allow_private_resolution).
	OriginPolicyPrivateResolution OriginPolicy = "private_resolution"
	// OriginPolicyLab: FINGERPRINT_E2E_LAB_ORIGIN, lab evidence only.
	OriginPolicyLab OriginPolicy = "lab"
)

// E2ETarget is where one run's audits go.
type E2ETarget struct {
	// Origin is the normalized origin: lower case, no trailing slash.
	Origin string
	Policy OriginPolicy
}

// Host is the host name of the origin, for run records, logs and notices.
func (t E2ETarget) Host() string {
	u, err := url.Parse(t.Origin)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// ResolveE2ETarget returns where end-to-end audits go: d.E2ELabOrigin with
// the lab policy when it is set; else the e2e_base_url setting of s, with
// the private-resolution policy when e2e_allow_private_resolution is on and
// the public one otherwise. An empty or invalid base URL is refused with a
// console message: audits never fall back to another address.
func ResolveE2ETarget(s *operation_setting.FingerprintSetting, d Deps) (E2ETarget, error) {
	if d.E2ELabOrigin != "" {
		if err := ValidateE2ELabOrigin(d.E2ELabOrigin); err != nil {
			return E2ETarget{}, common.NewMessage("End-to-end audits are not configured")
		}
		return E2ETarget{Origin: normalizeE2EOrigin(d.E2ELabOrigin), Policy: OriginPolicyLab}, nil
	}
	if s == nil || s.E2EBaseURL == "" || operation_setting.ValidateFingerprintE2EBaseURL(s.E2EBaseURL) != nil {
		return E2ETarget{}, common.NewMessage("The public API base URL of end-to-end audits is not configured")
	}
	target := E2ETarget{Origin: normalizeE2EOrigin(s.E2EBaseURL), Policy: OriginPolicyPublic}
	if s.E2EAllowPrivateResolution {
		target.Policy = OriginPolicyPrivateResolution
	}
	return target, nil
}

// normalizeE2EOrigin lower-cases an origin and drops its trailing slash.
func normalizeE2EOrigin(origin string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(origin)), "/")
}

// ValidateE2ELabOrigin checks a FINGERPRINT_E2E_LAB_ORIGIN value with the
// rules ResolveE2ETarget applies to Deps.E2ELabOrigin, so the startup wiring
// can ignore an invalid value (with a SysError line) instead of every run
// failing: an http or https origin without credentials, path, query or
// fragment, whose host, when it is an IP literal, is outside
// common.OriginLockedBlockedRanges.
func ValidateE2ELabOrigin(origin string) error {
	return validateE2ETarget(E2ETarget{Origin: normalizeE2EOrigin(origin), Policy: OriginPolicyLab})
}

// validateE2ETarget checks a normalized target against its policy: outside
// the lab the base URL rules of e2e_base_url; in the lab an http or https
// origin without credentials, path, query or fragment, and no IP literal in
// a blocked range. The origin-locked client enforces the address rules of
// each policy again when it dials, for resolved addresses too.
func validateE2ETarget(t E2ETarget) error {
	switch t.Policy {
	case OriginPolicyPublic, OriginPolicyPrivateResolution:
		if t.Origin == "" || operation_setting.ValidateFingerprintE2EBaseURL(t.Origin) != nil || strings.HasSuffix(t.Origin, "/") {
			return errors.New("fingerprint: the end-to-end origin is not an https origin")
		}
	case OriginPolicyLab:
		u, err := url.Parse(t.Origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Opaque != "" ||
			u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(t.Origin, "#") {
			return errors.New("fingerprint: the lab origin is not an http or https origin")
		}
		// netip also parses zoned IPv6 literals, which net.ParseIP rejects.
		if addr, err := netip.ParseAddr(u.Hostname()); err == nil &&
			common.IsIpInCIDRList(net.IP(addr.AsSlice()), common.OriginLockedBlockedRanges()) {
			return errors.New("fingerprint: the lab origin is in a blocked address range")
		}
	default:
		return fmt.Errorf("fingerprint: unknown network policy %q", t.Policy)
	}
	return nil
}

// E2EConfig configures an EndToEndExecutor.
type E2EConfig struct {
	Target E2ETarget
	// TokenKey is the audit token's key without the "sk-" prefix. It lives
	// only in memory; it is never marshalled or printed.
	TokenKey string `json:"-"`
	Profile  ClientProfile
}

// Format prints the configuration with the key masked, for every verb.
func (c E2EConfig) Format(f fmt.State, _ rune) {
	key := ""
	if c.TokenKey != "" {
		key = "***"
	}
	text := fmt.Sprintf("{Origin:%s Policy:%s Profile:%s TokenKey:%s}", c.Target.Origin, c.Target.Policy, c.Profile.ID, key)
	if c.TokenKey != "" {
		text = strings.ReplaceAll(text, c.TokenKey, "***")
	}
	_, _ = io.WriteString(f, text)
}

// EndToEndExecutor sends probes to the site's public API as an ordinary
// client with the audit token, so they take the path every user request
// takes. It is safe for concurrent use; a run builds one per tick and
// closes it at the end. It never follows redirects and never retries: a
// retry would send a probe twice.
type EndToEndExecutor struct {
	cfg      E2EConfig
	client   *http.Client
	redactor Redactor
	// onWrote, when set, is called with the time a request was completely
	// written (a test seam; nil in production).
	onWrote func(time.Time)
}

var _ ProbeExecutor = (*EndToEndExecutor)(nil)

// maxTokenKeyLen bounds the audit token key.
const maxTokenKeyLen = 1024

// NewEndToEndExecutor validates cfg (the origin against its policy, a key
// of 8 to 1024 printable ASCII bytes, a valid profile that covers every
// protocol) and returns an executor that sends through a copy of client
// (the origin-locked client of the target) that never follows redirects.
func NewEndToEndExecutor(cfg E2EConfig, client *http.Client) (*EndToEndExecutor, error) {
	if err := validateE2ETarget(cfg.Target); err != nil {
		return nil, err
	}
	if len(cfg.TokenKey) < minAPIKeyLen || len(cfg.TokenKey) > maxTokenKeyLen ||
		strings.ContainsFunc(cfg.TokenKey, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, errors.New("fingerprint: the audit token key must be 8 to 1024 printable ASCII characters")
	}
	if err := validateClientProfile(cfg.Profile); err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("fingerprint: NewEndToEndExecutor needs an HTTP client")
	}
	scoped := *client
	scoped.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &EndToEndExecutor{cfg: cfg, client: &scoped, redactor: NewRedactor(cfg.TokenKey)}, nil
}

// Format prints the executor's origin, policy and profile with the key
// masked (a value receiver, so a copy of the executor is masked too).
func (e EndToEndExecutor) Format(f fmt.State, verb rune) {
	_, _ = io.WriteString(f, "EndToEndExecutor")
	e.cfg.Format(f, verb)
}

// Close releases the idle connections of the executor's client.
func (e *EndToEndExecutor) Close() {
	e.client.CloseIdleConnections()
}

// Do sends req to the site's public API and returns the response with the
// usage_missing rule applied; see ProbeExecutor for the error contract. The
// per-request timeout comes from ctx, or is DefaultProbeTimeout when ctx
// has no deadline.
func (e *EndToEndExecutor) Do(ctx context.Context, req ProbeRequest) (ProbeResponse, error) {
	ctx, cancel := withDefaultDeadline(ctx)
	defer cancel()
	out, err := e.do(ctx, req)
	e.redactor.Response(&out)
	return out, e.redactor.Error(err)
}

func (e *EndToEndExecutor) do(ctx context.Context, req ProbeRequest) (ProbeResponse, error) {
	call, err := ClientRequest(req)
	if err != nil {
		return ProbeResponse{}, err
	}
	trace := writeTrace{onWrote: e.onWrote}
	httpReq, err := http.NewRequestWithContext(trace.context(ctx), http.MethodPost, e.cfg.Target.Origin+call.Path, bytes.NewReader(call.Body))
	if err != nil {
		return ProbeResponse{}, fmt.Errorf("fingerprint: build request: %w", err)
	}
	e.setHeaders(httpReq.Header, req.Protocol)
	// ValidateProbeRequest (in ClientRequest) allowed only anthropic-beta.
	for name, value := range req.Headers {
		httpReq.Header.Set(name, value)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if httpReq.Header.Get("Accept") == "" {
		if call.Stream {
			httpReq.Header.Set("Accept", "text/event-stream")
		} else {
			httpReq.Header.Set("Accept", "application/json")
		}
	}
	sending := time.Now()
	resp, err := e.client.Do(httpReq)
	if err != nil {
		return ProbeResponse{RequestSent: trace.written()}, fmt.Errorf("fingerprint: send request: %w", err)
	}
	defer resp.Body.Close()
	out, err := ReadResponse(resp.Body, ResponseMeta{
		Protocol: req.Protocol,
		Stream:   req.Stream,
		Status:   resp.StatusCode,
		Header:   resp.Header,
		Start:    trace.start(sending),
	})
	NormalizeRelayedUsage(&out, req.Stream)
	return out, err
}

// setHeaders sets the profile's headers for protocol and then the
// credentials the way the protocol's SDK sends them, always in a header
// (never ?key= in the URL) and with nothing appended to the key ("sk-<key>-
// <n>" pins a channel, which only administrators may do).
func (e *EndToEndExecutor) setHeaders(h http.Header, protocol Protocol) {
	for _, field := range e.cfg.Profile.headersFor(protocol) {
		h.Set(field.Name, field.Value)
	}
	key := "sk-" + e.cfg.TokenKey
	switch protocol {
	case ProtocolAnthropic:
		h.Set("x-api-key", key)
		h.Set("anthropic-version", anthropicVersion)
	case ProtocolGemini:
		h.Set("x-goog-api-key", key)
	default:
		h.Set("Authorization", "Bearer "+key)
	}
}

// ListModels lists the models the site serves to the audit account's group
// (GET /v1/models, as the OpenAI SDK lists them), the health check at the
// start of a run. A failure comes with its class.
func (e *EndToEndExecutor) ListModels(ctx context.Context) ([]string, FailureClass, error) {
	ctx, cancel := withDefaultDeadline(ctx)
	defer cancel()
	models, out, err := e.listModels(ctx)
	e.redactor.Response(&out)
	err = e.redactor.Error(err)
	class := ClassifyE2EFailure(out, err)
	if class == FailureNone {
		return models, FailureNone, nil
	}
	if err == nil {
		if out.Error != nil {
			err = out.Error
		} else {
			err = fmt.Errorf("fingerprint: list models: HTTP %d", out.Status)
		}
	}
	return nil, class, err
}

func (e *EndToEndExecutor) listModels(ctx context.Context) ([]string, ProbeResponse, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, e.cfg.Target.Origin+"/v1/models", nil)
	if err != nil {
		return nil, ProbeResponse{}, fmt.Errorf("fingerprint: build request: %w", err)
	}
	e.setHeaders(httpReq.Header, ProtocolOpenAIChat)
	if httpReq.Header.Get("Accept") == "" {
		httpReq.Header.Set("Accept", "application/json")
	}
	resp, err := e.client.Do(httpReq)
	if err != nil {
		return nil, ProbeResponse{}, fmt.Errorf("fingerprint: send request: %w", err)
	}
	defer resp.Body.Close()
	out := ProbeResponse{Status: resp.StatusCode, Headers: KeepHeaders(resp.Header), RequestSent: true}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, out, readBody(resp.Body, ProtocolOpenAIChat, false, &out)
	}
	body, truncated, err := readLimited(resp.Body)
	out.Body, out.Truncated = body, truncated
	switch {
	case err != nil:
		return nil, out, fmt.Errorf("fingerprint: read response: %w", err)
	case truncated:
		return nil, out, ErrResponseTooLarge
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := common.Unmarshal(body, &list); err != nil || list.Data == nil {
		return nil, out, ErrMalformedResponse
	}
	models := make([]string, 0, len(list.Data))
	for _, item := range list.Data {
		if item.ID != "" {
			models = append(models, item.ID)
		}
	}
	return models, out, nil
}

// FailureClass is why an end-to-end request failed, for the runner's stop
// and retry decisions. Every class is a request error, never evidence about
// the model.
type FailureClass string

const (
	FailureNone FailureClass = ""
	// FailureUnauthorized: 401. Stop the run and notify root.
	FailureUnauthorized FailureClass = "account_unauthorized"
	// FailureUnfunded: 403 with insufficient_user_quota. Stop and notify.
	FailureUnfunded FailureClass = "account_unfunded"
	// FailureForbidden: any other 403 (group, model limit, IP). Stop.
	FailureForbidden FailureClass = "account_forbidden"
	// FailureModelUnavailable: model_not_found, no channel for the model.
	// The run is inconclusive.
	FailureModelUnavailable FailureClass = "model_unavailable"
	// FailureRateLimited: 429. Back off; a request error.
	FailureRateLimited FailureClass = "rate_limited"
	// FailureRedirect: 3xx, a misconfigured origin. Stop and notify.
	FailureRedirect FailureClass = "origin_redirect"
	// FailureNetworkRefused: the network policy refused the target
	// (common.ErrFetchTargetRefused). Stop and notify.
	FailureNetworkRefused FailureClass = "network_refused"
	// FailureTransport: dial, TLS, reset, deadline. The runner's retry
	// policy applies.
	FailureTransport FailureClass = "transport"
	// FailureUpstream: 5xx and other 4xx answers, and error envelopes in a
	// 2xx answer. A request error.
	FailureUpstream FailureClass = "upstream_error"
	// FailureIncomplete: a malformed, cut or oversized answer.
	FailureIncomplete FailureClass = "incomplete"
)

// Error codes new-api answers with (relaykit/types/error.go).
const (
	relayCodeInsufficientUserQuota = "insufficient_user_quota"
	relayCodeModelNotFound         = "model_not_found"
)

// ClassifyE2EFailure classifies the outcome of an end-to-end request;
// FailureNone for a 2xx answer read without error. The status decides
// before a read error does. new-api's own errors in the Anthropic format
// carry no code, so a 403 for an unfunded account answered on /v1/messages
// classifies as FailureForbidden; both stop the run.
func ClassifyE2EFailure(resp ProbeResponse, err error) FailureClass {
	if errors.Is(err, common.ErrFetchTargetRefused) {
		return FailureNetworkRefused
	}
	errorCode := func(code string) bool {
		return resp.Error != nil && (resp.Error.Code == code || resp.Error.Type == code)
	}
	switch {
	case resp.Status >= 300 && resp.Status < 400:
		return FailureRedirect
	case resp.Status == http.StatusUnauthorized:
		return FailureUnauthorized
	case resp.Status == http.StatusForbidden && errorCode(relayCodeInsufficientUserQuota):
		return FailureUnfunded
	case resp.Status == http.StatusForbidden:
		return FailureForbidden
	case (resp.Status < 200 || resp.Status >= 300) && resp.Status != 0 && errorCode(relayCodeModelNotFound):
		return FailureModelUnavailable
	case resp.Status == http.StatusTooManyRequests:
		return FailureRateLimited
	}
	switch {
	case errors.Is(err, ErrIncompleteResponse), errors.Is(err, ErrMalformedResponse), errors.Is(err, ErrResponseTooLarge):
		return FailureIncomplete
	case err != nil:
		return FailureTransport
	case resp.Status < 200 || resp.Status >= 300 || resp.Error != nil:
		return FailureUpstream
	}
	return FailureNone
}

// AuditProtocol is the protocol the KBF, FC and LINEUP requests of an
// audit use: override (a per-model audit_protocol) when it names a protocol
// new-api serves, else the protocol of the baseline. L1 always uses the
// baseline protocol and L0 the vendor-native one; the runner applies those.
func AuditProtocol(baseline BaselineData, override Protocol) Protocol {
	if override != "" && slices.Contains(publicProtocols, override) {
		return override
	}
	return baseline.Protocol
}

// PriceBasisReferenceList prices calls at the list prices of the baseline's
// reference (price_*_per_m).
const PriceBasisReferenceList = "reference_list"

// Price is the list price a charge is computed at.
type Price struct {
	// InPerM and OutPerM are USD per million tokens.
	InPerM, OutPerM float64
	// Basis names where the prices come from, such as
	// PriceBasisReferenceList.
	Basis string
}

// RequestCharge is what one call is booked at.
type RequestCharge struct {
	InputTokens, OutputTokens int64
	// Estimated: the usage was missing or zeroed (or 0/0 next to a
	// non-empty answer, as references report it), so the counts are the
	// worst case; on the audited side also a reported count past the worst
	// case, booked at the worst case (ChargeOf).
	Estimated bool
	// USD is the charge at the price.
	USD float64
	// PriceBasis is Price.Basis.
	PriceBasis string
}

// ChargeOf is what req cost on the audited side: usageCharge, with each
// reported count bounded by the worst case of req (worstCaseTokens; the
// output by max_tokens when the request sets one). The audited channel
// writes the usage it reports, so a count past the worst case is booked at
// the worst case and the charge marked estimated: a channel cannot drain
// the e2e pool by inflating it.
func ChargeOf(req ProbeRequest, resp ProbeResponse, err error, p Price) RequestCharge {
	charge := usageCharge(req, resp, err, p)
	if charge.Estimated {
		return charge
	}
	input, output := worstCaseTokens(req)
	if req.MaxTokens <= 0 {
		output = charge.OutputTokens
	}
	if charge.InputTokens <= input && charge.OutputTokens <= output {
		return charge
	}
	charge.InputTokens, charge.OutputTokens = min(charge.InputTokens, input), min(charge.OutputTokens, output)
	charge.Estimated = true
	charge.USD = (float64(charge.InputTokens)*p.InPerM + float64(charge.OutputTokens)*p.OutPerM) / 1e6
	return charge
}

// usageCharge is what req cost at p: the reported usage when there is any;
// else, whenever the upstream may have generated (a 2xx or 5xx answer, or
// a request that got no answer after it was written or was cancelled), the
// worst case registration also charges: one input token per two bytes plus
// overheads and the whole output limit. A rejection or a request that
// never left costs nothing.
func usageCharge(req ProbeRequest, resp ProbeResponse, err error, p Price) RequestCharge {
	charge := RequestCharge{PriceBasis: p.Basis}
	u := resp.Usage
	reported := u.Input != nil || u.Output != nil
	zeroNextToText := reported && (u.Input == nil || *u.Input == 0) && (u.Output == nil || *u.Output == 0) &&
		strings.TrimSpace(resp.Text) != ""
	switch {
	case reported && !zeroNextToText:
		if u.Input != nil {
			charge.InputTokens = int64(max(*u.Input, 0))
		}
		if u.Output != nil {
			charge.OutputTokens = int64(max(*u.Output, 0))
		}
	case resp.Status >= 200 && resp.Status < 300, resp.Status >= 500,
		resp.Status == 0 && (resp.RequestSent || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		charge.InputTokens, charge.OutputTokens = worstCaseTokens(req)
		charge.Estimated = true
	}
	charge.USD = (float64(charge.InputTokens)*p.InPerM + float64(charge.OutputTokens)*p.OutPerM) / 1e6
	return charge
}

// ReferenceChargeOf is what a call to the reference cost (a LINEUP
// reference call, the L0 replay, a drift check's request): usageCharge at
// the list price, its counts not bounded (the reference bills the
// operator for what it reports), raised to the cost the router reported
// (usage.cost plus, for a request billed to the account's own provider
// key, the upstream cost) when that is higher, as registration charges it
// (answerCost). The audited side stays at ChargeOf: a cost field in a
// relayed response is under the audited channel's control.
func ReferenceChargeOf(req ProbeRequest, resp ProbeResponse, err error, p Price) RequestCharge {
	charge := usageCharge(req, resp, err, p)
	charge.USD = max(charge.USD, reportedCost(resp))
	return charge
}

// worstCaseTokens bounds the tokens of req before it is sent: one input
// token per two bytes of text plus overheads (no script needs more), and
// the whole output limit.
func worstCaseTokens(req ProbeRequest) (input, output int64) {
	size := len(req.RawHistory)
	for _, m := range req.Messages {
		size += len(m.Content)
	}
	for _, tool := range req.Tools {
		size += len(tool.Name) + len(tool.Description) + 512
	}
	return int64(size/2 + 16*len(req.Messages) + 64), int64(max(req.MaxTokens, 0))
}

// NewAuditAccountExecutor builds one run's executor for acc. In order, each
// failure stopping the run before any probe of the tick:
//  1. acc is active;
//  2. its sealed key opens (else a refusal that matches
//     ErrAuditAccountKeyUnreadable);
//  3. CheckAuditAccountRows passes (else an error that matches
//     ErrAuditAccountTampered);
//  4. d.AuditGroupCheck accepts the account's groups;
//  5. the target resolves, d.NewE2EClient builds its client and
//     NewEndToEndExecutor accepts the configuration.
//
// The runner builds it once per run per tick, so a change made while a run
// is in progress stops the run at the next tick. The key it sends is always
// the opened sealed copy; tokens.key is read only inside
// CheckAuditAccountRows, hashed for the comparison.
func NewAuditAccountExecutor(acc *model.FpAuditAccount, s *operation_setting.FingerprintSetting, d Deps, profile ClientProfile) (*EndToEndExecutor, E2ETarget, error) {
	if acc == nil {
		return nil, E2ETarget{}, errors.New("fingerprint: no audit account")
	}
	if acc.Status != model.FpAuditAccountStatusActive {
		return nil, E2ETarget{}, common.NewMessage("Audit account {{id}} is retired", map[string]any{"id": acc.Id})
	}
	key, err := openAuditAccountKey(acc)
	if err != nil {
		return nil, E2ETarget{}, err
	}
	if err := CheckAuditAccountRows(acc, key); err != nil {
		return nil, E2ETarget{}, err
	}
	if err := checkAuditGroups(d, acc.AccountGroup, acc.TokenGroup); err != nil {
		return nil, E2ETarget{}, err
	}
	target, err := ResolveE2ETarget(s, d)
	if err != nil {
		return nil, E2ETarget{}, err
	}
	if d.NewE2EClient == nil {
		return nil, target, common.NewMessage("End-to-end audits are not configured")
	}
	client, err := d.NewE2EClient(target)
	if err != nil {
		return nil, target, err
	}
	executor, err := NewEndToEndExecutor(E2EConfig{Target: target, TokenKey: key, Profile: profile}, client)
	if err != nil {
		client.CloseIdleConnections()
		return nil, target, err
	}
	return executor, target, nil
}
