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
	"math/rand/v2"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// HeaderField is one request header of a client profile.
type HeaderField struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ClientProfile is the header set one kind of client sends to new-api's
// public API. A channel with header passthrough forwards client headers to
// its upstream, and Anthropic-type channels forward anthropic-* headers
// from every client, so end-to-end audits send the headers of a real client
// instead of Go's default User-Agent. Headers holds a list per protocol ("*" for the
// protocols without a list of their own). The end-to-end executor sets the
// content type, the accept header (unless the list sets one) and the
// credential headers itself; the settings validator refuses lists that set
// those or any other credential, framing or address header.
type ClientProfile struct {
	ID      string                   `json:"id"`
	Headers map[string][]HeaderField `json:"headers"`
}

// publicProtocols are the protocols new-api serves to its users, whatever
// the channel type. A client profile covers each of them, with its own list
// or the "*" list.
var publicProtocols = []Protocol{ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropic, ProtocolGemini}

// headersFor is the header list the profile sends with protocol p: its own
// list, else the "*" list.
func (p ClientProfile) headersFor(protocol Protocol) []HeaderField {
	if headers, ok := p.Headers[string(protocol)]; ok {
		return headers
	}
	return p.Headers["*"]
}

// validateClientProfile checks p with the settings validator of
// e2e_client_profiles and requires a header list for every protocol, so a
// request never goes out with Go's own User-Agent.
func validateClientProfile(p ClientProfile) error {
	encoded, err := common.Marshal([]ClientProfile{p})
	if err != nil {
		return err
	}
	if err := operation_setting.ValidateFingerprintOption(operation_setting.FingerprintOptionKeyPrefix+"e2e_client_profiles", string(encoded)); err != nil {
		return err
	}
	for _, protocol := range publicProtocols {
		if len(p.headersFor(protocol)) == 0 {
			return common.NewMessage("Client profile {{id}} must set a User-Agent header", map[string]any{"id": p.ID})
		}
	}
	return nil
}

// ClientProfiles returns the usable client profiles of s: those of the
// e2e_client_profiles setting that pass validateClientProfile (the setting
// accepts a profile that covers only some protocols, which the end-to-end
// executor refuses), or the built-in profiles when the setting is empty or
// has none.
func ClientProfiles(s *operation_setting.FingerprintSetting) []ClientProfile {
	if s == nil || s.E2EClientProfiles == "" {
		return defaultClientProfiles()
	}
	var profiles []ClientProfile
	if err := common.UnmarshalJsonStr(s.E2EClientProfiles, &profiles); err != nil {
		return defaultClientProfiles()
	}
	usable := make([]ClientProfile, 0, len(profiles))
	for _, profile := range profiles {
		if validateClientProfile(profile) == nil {
			usable = append(usable, profile)
		}
	}
	if len(usable) == 0 {
		return defaultClientProfiles()
	}
	return usable
}

// SelectClientProfile draws one profile uniformly from ps (zero when ps is
// empty). A run keeps the profile it drew, as a real client keeps its SDK.
func SelectClientProfile(ps []ClientProfile, r *rand.Rand) ClientProfile {
	if len(ps) == 0 {
		return ClientProfile{}
	}
	return ps[r.IntN(len(ps))]
}

// defaultClientProfiles are the built-in profiles: the official SDKs of the
// three vendors in Python and in Node.js (one profile per language, since a
// run may send more than one protocol and an application keeps its
// language), and a plain HTTP client.
//
// The SDK headers were captured on 2026-12-08 from requests sent by openai
// 3.66.0, anthropic 2.18.0 and google-genai 3.8.0 on CPython 3.13.18, and by
// openai 7.71.0, @anthropic-ai/sdk 1.18.0 and @google/genai 3.8.0 on Node.js
// v22.23.5, all on Linux x64. Stale versions become a fingerprint of their
// own: the operator refreshes them through e2e_client_profiles. Left out:
// the headers the executor sets (credentials, Content-Type) and those Go
// sets itself (Accept-Encoding, Connection, Host, Content-Length). The
// anthropic-version header is left out too: the executor pins it to the
// version the baselines were registered with, while these SDK releases send
// a newer one.
func defaultClientProfiles() []ClientProfile {
	pythonOpenAI := []HeaderField{
		{"accept", "application/json"},
		{"user-agent", "OpenAI/Python 3.66.0"},
		{"x-stainless-lang", "python"},
		{"x-stainless-package-version", "3.66.0"},
		{"x-stainless-os", "Linux"},
		{"x-stainless-arch", "x64"},
		{"x-stainless-runtime", "CPython"},
		{"x-stainless-runtime-version", "3.13.18"},
		{"x-stainless-async", "false"},
		{"x-stainless-retry-count", "0"},
		{"x-stainless-read-timeout", "600"},
	}
	nodeOpenAI := []HeaderField{
		{"accept", "application/json"},
		{"user-agent", "OpenAI/JS 7.71.0"},
		{"x-stainless-retry-count", "0"},
		{"x-stainless-lang", "js"},
		{"x-stainless-package-version", "7.71.0"},
		{"x-stainless-os", "Linux"},
		{"x-stainless-arch", "x64"},
		{"x-stainless-runtime", "node"},
		{"x-stainless-runtime-version", "v22.23.5"},
		{"accept-language", "*"},
		{"sec-fetch-mode", "cors"},
	}
	return []ClientProfile{
		{ID: "python-sdk", Headers: map[string][]HeaderField{
			string(ProtocolOpenAIChat):      pythonOpenAI,
			string(ProtocolOpenAIResponses): pythonOpenAI,
			string(ProtocolAnthropic): {
				{"x-stainless-timeout", "600"},
				{"x-stainless-retry-count", "0"},
				{"x-stainless-read-timeout", "600"},
				{"Accept", "application/json"},
				{"User-Agent", "Anthropic/Python 2.18.0"},
				{"X-Stainless-Lang", "python"},
				{"X-Stainless-Package-Version", "2.18.0"},
				{"X-Stainless-OS", "Linux"},
				{"X-Stainless-Arch", "x64"},
				{"X-Stainless-Runtime", "CPython"},
				{"X-Stainless-Runtime-Version", "3.13.18"},
				{"X-Stainless-Async", "false"},
			},
			string(ProtocolGemini): {
				{"Accept", "*/*"},
				{"user-agent", "google-genai-sdk/3.8.0 gl-python/3.13.18"},
				{"x-goog-api-client", "google-genai-sdk/3.8.0 gl-python/3.13.18"},
			},
		}},
		{ID: "node-sdk", Headers: map[string][]HeaderField{
			string(ProtocolOpenAIChat):      nodeOpenAI,
			string(ProtocolOpenAIResponses): nodeOpenAI,
			string(ProtocolAnthropic): {
				{"Accept", "application/json"},
				{"User-Agent", "Anthropic/JS 1.18.0"},
				{"X-Stainless-Retry-Count", "0"},
				{"X-Stainless-Timeout", "600"},
				{"X-Stainless-Lang", "js"},
				{"X-Stainless-Package-Version", "1.18.0"},
				{"X-Stainless-OS", "Linux"},
				{"X-Stainless-Arch", "x64"},
				{"X-Stainless-Runtime", "node"},
				{"X-Stainless-Runtime-Version", "v22.23.5"},
				{"accept-language", "*"},
				{"sec-fetch-mode", "cors"},
			},
			string(ProtocolGemini): {
				{"User-Agent", "google-genai-sdk/3.8.0 gl-node/v22.23.5"},
				{"x-goog-api-client", "google-genai-sdk/3.8.0 gl-node/v22.23.5"},
				{"accept", "*/*"},
				{"accept-language", "*"},
				{"sec-fetch-mode", "cors"},
			},
		}},
		{ID: "plain-http", Headers: map[string][]HeaderField{
			"*": {
				{"User-Agent", "python-requests/2.34.2"},
				{"Accept", "*/*"},
			},
		}},
	}
}
