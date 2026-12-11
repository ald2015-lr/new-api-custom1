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
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// The model catalogs one-click setup reads: OpenRouter's public model list
// and per-model endpoints (key-less: no key is ever sent where it is not
// needed), and the official model lists of the vendors root stored a key
// for. Every call goes through Deps.HTTPClient (the strict SSRF-protected
// client: https, port 443, public addresses, no environment proxy,
// credential headers dropped on a cross-host redirect), with a time-out and
// a body cap, and the answers are cached per node. A failed fetch is cached
// briefly too, so a blocked host costs one wait every five minutes. The
// shapes are read defensively: a member that is missing or of another type
// leaves its value unknown.

const (
	catalogTTL            = 6 * time.Hour
	catalogFailureTTL     = 5 * time.Minute
	catalogTimeout        = 10 * time.Second
	catalogMaxBody        = 16 << 20
	endpointsTTL          = time.Hour
	endpointsTimeout      = 5 * time.Second
	endpointsMaxBody      = 1 << 20
	officialListTTL       = time.Hour
	officialListTimeout   = 10 * time.Second
	officialListMaxBody   = 4 << 20
	officialListMaxPages  = 5
	catalogSearchMaxLimit = 50
)

// ErrCatalogUnavailable is the console's text when the OpenRouter list
// could not be loaded.
var ErrCatalogUnavailable = common.NewMessage("The OpenRouter model list could not be loaded; enter the model id and prices by hand")

// errBodyTooLarge refuses an oversized body instead of truncating it;
// errTransport marks a call that got no HTTP answer.
var (
	errBodyTooLarge = errors.New("fingerprint: the response body is too large")
	errTransport    = errors.New("fingerprint: transport failure")
)

// CatalogModel is one model of the OpenRouter catalog. Prices are USD per
// million tokens (and per request), 0 with PriceKnown false when the list
// gave no usable price.
type CatalogModel struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Vendor        string  `json:"vendor"`
	InputPerM     float64 `json:"input_per_m"`
	OutputPerM    float64 `json:"output_per_m"`
	RequestUSD    float64 `json:"request_usd"`
	ContextLength int64   `json:"context_length"`
	Created       int64   `json:"created"`
	PriceKnown    bool    `json:"-"`
}

// catalogState is this node's cached catalog, kept for ttl from at.
// generation changes on every reset, so a fetch started before a reset
// never stores its answer after it.
var catalogState struct {
	sync.Mutex
	generation int64
	fetching   chan struct{}
	at         time.Time
	ttl        time.Duration
	ok         bool
	models     []CatalogModel
	fetchedAt  int64
}

// catalogURL is the public OpenRouter model list.
var catalogURL = "https://" + openRouterHost + "/api/v1/models"

// Catalog returns the cached OpenRouter catalog, fetching it when the cache
// expired (one fetch at a time). The fetch is shared and not tied to the
// request that started it: it runs to its own 10-second time-out, so a
// caller that gives up (a closed dialog, a newer search) never leaves a
// failure cached for five minutes. A refresh that fails while an earlier
// list is held keeps serving that list (its fetched_at says how old it is)
// and tries again after five minutes. A caller waits for the fetch or for
// its ctx. ok is false when no list could be loaded.
func Catalog(ctx context.Context) (models []CatalogModel, fetchedAt int64, ok bool) {
	for {
		catalogState.Lock()
		now := CurrentDeps().Now()
		if !catalogState.at.IsZero() && now.Sub(catalogState.at) < catalogState.ttl && !now.Before(catalogState.at) {
			models, fetchedAt, ok = catalogState.models, catalogState.fetchedAt, catalogState.ok
			catalogState.Unlock()
			return models, fetchedAt, ok
		}
		wait := catalogState.fetching
		if wait == nil {
			wait = make(chan struct{})
			catalogState.fetching = wait
			go refreshCatalog(context.WithoutCancel(ctx), catalogState.generation, wait)
		}
		catalogState.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, 0, false
		}
	}
}

// refreshCatalog fetches the catalog and stores the answer (a failure for
// five minutes) unless the cache was reset meanwhile, then closes done.
func refreshCatalog(ctx context.Context, generation int64, done chan struct{}) {
	defer close(done)
	fetched, err := fetchCatalog(ctx)
	if err != nil {
		common.SysError(common.LogText("fingerprint catalog: the OpenRouter model list could not be loaded: %v", err))
	}
	catalogState.Lock()
	defer catalogState.Unlock()
	if catalogState.generation != generation {
		return
	}
	catalogState.at, catalogState.fetching, catalogState.ttl = CurrentDeps().Now(), nil, catalogFailureTTL
	if err != nil {
		// An earlier list, if any, stays in use until the next try.
		catalogState.ok = catalogState.ok && len(catalogState.models) > 0
		return
	}
	catalogState.ok, catalogState.models, catalogState.fetchedAt, catalogState.ttl = true, fetched, catalogState.at.Unix(), catalogTTL
}

// resetCatalogCache drops the cached catalog, endpoints and official lists.
func resetCatalogCache() {
	catalogState.Lock()
	catalogState.generation++
	catalogState.at, catalogState.ttl, catalogState.ok, catalogState.models, catalogState.fetching = time.Time{}, 0, false, nil, nil
	catalogState.Unlock()
	endpointsCache.Range(func(k, _ any) bool { endpointsCache.Delete(k); return true })
	officialListCache.Range(func(k, _ any) bool { officialListCache.Delete(k); return true })
}

// getJSON fetches url with header through Deps.HTTPClient, refusing a body
// larger than limit, and decodes it into v.
func getJSON(ctx context.Context, rawURL string, header http.Header, timeout time.Duration, limit int64, v any) (int, error) {
	client := CurrentDeps().HTTPClient
	if client == nil {
		return 0, errHTTPClientMissing
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	for name, values := range header {
		req.Header[name] = values
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errTransport, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, err
	}
	if int64(len(body)) > limit {
		return resp.StatusCode, errBodyTooLarge
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("fingerprint: HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, common.Unmarshal(body, v)
}

// perMillion reads an OpenRouter price (a decimal string of USD per token)
// as USD per million tokens; false for a missing, non-numeric, negative or
// infinite value.
func perMillion(v any) (float64, bool) {
	var f float64
	switch typed := v.(type) {
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	case float64:
		f = typed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return f * 1e6, true
}

func numberOf(v any) int64 {
	if f, ok := v.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return int64(f)
	}
	return 0
}

// catalogVendor is the vendor of an OpenRouter id (the part before "/").
func catalogVendor(id string) string {
	vendor, _, _ := strings.Cut(id, "/")
	if slices.Contains([]string{VendorGoogle, VendorAnthropic, VendorOpenAI}, vendor) {
		return vendor
	}
	return ""
}

// parseCatalog reads data[] of the list; an item without a string id is
// skipped, other missing members leave their values unknown.
func parseCatalog(raw map[string]any) []CatalogModel {
	data, _ := raw["data"].([]any)
	models := make([]CatalogModel, 0, len(data))
	for _, entry := range data {
		item, _ := entry.(map[string]any)
		id, _ := item["id"].(string)
		if id == "" {
			continue
		}
		m := CatalogModel{ID: id, Vendor: catalogVendor(id), ContextLength: numberOf(item["context_length"]), Created: numberOf(item["created"])}
		m.Name, _ = item["name"].(string)
		pricing, _ := item["pricing"].(map[string]any)
		in, inOK := perMillion(pricing["prompt"])
		out, outOK := perMillion(pricing["completion"])
		if inOK && outOK {
			m.InputPerM, m.OutputPerM, m.PriceKnown = in, out, true
		}
		if request, ok := perMillion(pricing["request"]); ok {
			m.RequestUSD = request / 1e6
		}
		models = append(models, m)
	}
	return models
}

func fetchCatalog(ctx context.Context) ([]CatalogModel, error) {
	var raw map[string]any
	// The list is public: no key is sent.
	if _, err := getJSON(ctx, catalogURL, nil, catalogTimeout, catalogMaxBody, &raw); err != nil {
		return nil, err
	}
	models := parseCatalog(raw)
	if len(models) == 0 {
		return nil, errors.New("fingerprint: the OpenRouter model list is empty")
	}
	return models, nil
}

// SearchCatalog filters the catalog by a case-insensitive substring of the
// id or name and by vendor, newest first, at most limit (1..50).
func SearchCatalog(models []CatalogModel, q, vendor string, limit int) []CatalogModel {
	q = strings.ToLower(strings.TrimSpace(q))
	limit = min(max(limit, 1), catalogSearchMaxLimit)
	out := []CatalogModel{}
	for _, m := range models {
		if vendor != "" && m.Vendor != vendor {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(m.ID), q) && !strings.Contains(strings.ToLower(m.Name), q) {
			continue
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b CatalogModel) int { return cmp.Or(cmp.Compare(b.Created, a.Created), cmp.Compare(a.ID, b.ID)) })
	return out[:min(len(out), limit)]
}

// ---------------------------------------------------------------------------
// Matching
// ---------------------------------------------------------------------------

var (
	catalogIDDashDigits = regexp.MustCompile(`(\d)-(\d)`)
	catalogIDSuffix     = regexp.MustCompile(`(?:-preview|-latest|-\d{8}|-\d{4}-\d{2}-\d{2})$`)
)

// NormalizeModelID is the comparable form of a model id: lower case, "."
// and "-" equivalent between digits, and a trailing -preview, -latest or
// date ignored.
func NormalizeModelID(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	for {
		next := catalogIDSuffix.ReplaceAllString(s, "")
		if next == s {
			break
		}
		s = next
	}
	for {
		next := catalogIDDashDigits.ReplaceAllString(s, "$1.$2")
		if next == s {
			return s
		}
		s = next
	}
}

// matchModel picks the catalog id of real (vendor's prefix): the exact
// "vendor/real", else the normalized match, preferring exact, then not a
// preview, then the newest. ids lists the candidate ids (with or without a
// vendor prefix); ok is false when none matches.
func matchModel(ids []string, created func(string) int64, vendor, real string) (string, bool) {
	exact := vendor + "/" + real
	if vendor == "" {
		exact = real
	}
	if slices.Contains(ids, exact) {
		return exact, true
	}
	want := NormalizeModelID(real)
	var matches []string
	for _, id := range ids {
		bare := id
		if _, rest, found := strings.Cut(id, "/"); found {
			bare = rest
		}
		bare = strings.TrimPrefix(bare, "models/")
		if NormalizeModelID(bare) == want {
			matches = append(matches, id)
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	slices.SortStableFunc(matches, func(a, b string) int {
		ap, bp := strings.Contains(a, "preview"), strings.Contains(b, "preview")
		if ap != bp {
			if ap {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(created(b), created(a)), cmp.Compare(a, b))
	})
	return matches[0], true
}

// MatchCatalogModel is matchModel over the OpenRouter catalog.
func MatchCatalogModel(models []CatalogModel, vendor, real string) (CatalogModel, bool) {
	ids := make([]string, 0, len(models))
	byID := make(map[string]CatalogModel, len(models))
	for _, m := range models {
		if vendor != "" && m.Vendor != vendor {
			continue
		}
		ids = append(ids, m.ID)
		byID[m.ID] = m
	}
	id, ok := matchModel(ids, func(id string) int64 { return byID[id].Created }, vendor, real)
	return byID[id], ok
}

// ---------------------------------------------------------------------------
// Endpoints
// ---------------------------------------------------------------------------

var (
	endpointsCache sync.Map // id -> endpointsEntry
	endpointIDRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}/[a-z0-9][a-z0-9._:~-]{0,127}$`)
)

type endpointsEntry struct {
	providers []string
	at        time.Time
}

// EndpointProviders lists the provider slugs that serve an OpenRouter id:
// tag when present, else provider_name lower-cased with spaces made "-".
// An id that fails the path pattern, or (while the catalog is available) is
// not one of its ids, is never requested.
func EndpointProviders(ctx context.Context, id string, catalog []CatalogModel) ([]string, error) {
	if !endpointIDRe.MatchString(id) || catalog != nil && !slices.ContainsFunc(catalog, func(m CatalogModel) bool { return m.ID == id }) {
		return nil, errors.New("fingerprint: not a catalog model id")
	}
	now := CurrentDeps().Now()
	if cached, ok := endpointsCache.Load(id); ok {
		entry := cached.(endpointsEntry)
		if now.Sub(entry.at) < endpointsTTL && !now.Before(entry.at) {
			return entry.providers, nil
		}
	}
	author, slug, _ := strings.Cut(id, "/")
	rawURL := "https://" + openRouterHost + "/api/v1/models/" + url.PathEscape(author) + "/" + url.PathEscape(slug) + "/endpoints"
	var raw map[string]any
	if _, err := getJSON(ctx, rawURL, nil, endpointsTimeout, endpointsMaxBody, &raw); err != nil {
		return nil, err
	}
	data, _ := raw["data"].(map[string]any)
	list, _ := data["endpoints"].([]any)
	providers := []string{}
	for _, entry := range list {
		item, _ := entry.(map[string]any)
		slug, _ := item["tag"].(string)
		if slug == "" {
			name, _ := item["provider_name"].(string)
			slug = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), " ", "-")
		}
		// A tag may carry a variant after "/" ("google-vertex/global").
		slug, _, _ = strings.Cut(slug, "/")
		if slug != "" && !slices.Contains(providers, slug) {
			providers = append(providers, slug)
		}
	}
	endpointsCache.Store(id, endpointsEntry{providers: providers, at: now})
	return providers, nil
}

// ---------------------------------------------------------------------------
// Official lists
// ---------------------------------------------------------------------------

var officialListCache sync.Map // source -> officialListEntry

type officialListEntry struct {
	ids       []string
	at        time.Time
	keyUpdate int64
}

// OfficialModelIDs lists the model ids of a vendor's official API with
// row, the vendor's stored key the caller read (nil when it has none),
// cached an hour per source and keyed by the key's updated_at so a
// replaced key is not answered from the old key's list. Anthropic and
// Google lists are paged; at most five pages are read, and a page token is
// sent as an escaped query value. The key goes only in its header.
func OfficialModelIDs(ctx context.Context, vendor string, row *model.FpVendorKey) ([]string, error) {
	if row == nil || row.Source != vendor {
		return nil, common.NewMessage(ErrVendorKeyMissingKey.Key, map[string]any{"source": vendor})
	}
	now := CurrentDeps().Now()
	if cached, ok := officialListCache.Load(vendor); ok {
		entry := cached.(officialListEntry)
		if entry.keyUpdate == row.UpdatedAt && now.Sub(entry.at) < officialListTTL && !now.Before(entry.at) {
			return entry.ids, nil
		}
	}
	plain, err := Open(row.KeyEnc)
	if err != nil {
		return nil, err
	}
	key := string(plain)
	header := http.Header{}
	var ids []string
	switch vendor {
	case VendorOpenAI:
		header.Set("Authorization", "Bearer "+key)
		var raw map[string]any
		if _, err := getJSON(ctx, "https://"+officialHosts[VendorOpenAI]+"/v1/models", header, officialListTimeout, officialListMaxBody, &raw); err != nil {
			return nil, err
		}
		ids = listIDs(raw["data"], "id")
	case VendorAnthropic:
		header.Set("x-api-key", key)
		header.Set("anthropic-version", "2023-06-01")
		after := ""
		for range officialListMaxPages {
			pageURL := "https://" + officialHosts[VendorAnthropic] + "/v1/models?limit=1000"
			if after != "" {
				pageURL += "&after_id=" + url.QueryEscape(after)
			}
			var raw map[string]any
			if _, err := getJSON(ctx, pageURL, header, officialListTimeout, officialListMaxBody, &raw); err != nil {
				return nil, err
			}
			ids = append(ids, listIDs(raw["data"], "id")...)
			more, _ := raw["has_more"].(bool)
			after, _ = raw["last_id"].(string)
			if !more || after == "" {
				break
			}
		}
	case VendorGoogle:
		header.Set("x-goog-api-key", key)
		token := ""
		for range officialListMaxPages {
			pageURL := "https://" + officialHosts[VendorGoogle] + "/v1beta/models?pageSize=1000"
			if token != "" {
				pageURL += "&pageToken=" + url.QueryEscape(token)
			}
			var raw map[string]any
			if _, err := getJSON(ctx, pageURL, header, officialListTimeout, officialListMaxBody, &raw); err != nil {
				return nil, err
			}
			for _, name := range listIDs(raw["models"], "name") {
				ids = append(ids, strings.TrimPrefix(name, "models/"))
			}
			token, _ = raw["nextPageToken"].(string)
			if token == "" {
				break
			}
		}
	default:
		return nil, common.NewMessage("Unknown key source {{source}}", map[string]any{"source": vendor})
	}
	officialListCache.Store(vendor, officialListEntry{ids: ids, at: now, keyUpdate: row.UpdatedAt})
	return ids, nil
}

// listIDs reads member of every object of a JSON array.
func listIDs(v any, member string) []string {
	list, _ := v.([]any)
	ids := make([]string, 0, len(list))
	for _, entry := range list {
		item, _ := entry.(map[string]any)
		if id, ok := item[member].(string); ok && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}
