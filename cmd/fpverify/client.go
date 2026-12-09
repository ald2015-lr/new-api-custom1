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

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// requestTimeout bounds each request; maxResponseBytes each response.
	requestTimeout   = 60 * time.Second
	maxResponseBytes = 16 << 20
	// apiPrefix is where the gateway serves the public log endpoints.
	apiPrefix = "/api/fingerprints/log"
	// maxRedirects bounds the same-host redirects of one request.
	maxRedirects = 5
)

// fetcher makes the GET requests of a command: to the log's base URL (with
// the bearer token, when one is given) and to the anchor services (Rekor and
// the Bitcoin header sources, never with the token). Only https URLs are
// fetched, or http ones on a loopback host with --allow-http; a redirect
// to another host is refused.
type fetcher struct {
	client    *http.Client
	base      *url.URL
	allowHTTP bool
	bearer    string
}

func newFetcher(transport http.RoundTripper, baseURL string, allowHTTP bool, bearer string) (*fetcher, error) {
	f := &fetcher{allowHTTP: allowHTTP, bearer: bearer}
	if transport == nil {
		transport = http.DefaultTransport
	}
	f.client = &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("too many redirects")
		}
		if !strings.EqualFold(req.URL.Host, via[0].URL.Host) || req.URL.Scheme != via[0].URL.Scheme {
			return fmt.Errorf("refused a redirect from %s to another host or scheme", via[0].URL.Host)
		}
		return nil
	}}
	base, err := f.checkURL(baseURL)
	if err != nil {
		return nil, err
	}
	if base.RawQuery != "" || base.Fragment != "" {
		return nil, fmt.Errorf("the base URL %s must not have a query or fragment", baseURL)
	}
	base.Path = strings.TrimRight(base.Path, "/")
	f.base = base
	return f, nil
}

// checkURL parses rawURL and checks it may be fetched.
func (f *fetcher) checkURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return nil, fmt.Errorf("%q is not an absolute URL", rawURL)
	}
	if u.User != nil {
		return nil, fmt.Errorf("the URL %s must not carry credentials", u.Redacted())
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !f.allowHTTP || !isLoopbackHost(u.Hostname()) {
			return nil, fmt.Errorf("the URL %s must use https (http only with --allow-http on a loopback host)", u.Redacted())
		}
	default:
		return nil, fmt.Errorf("the URL %s must use https", u.Redacted())
	}
	return u, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// get fetches rawURL and returns the body of a 200 reply. Any other status,
// an oversized body or a transport error is an incompleteError. The bearer
// token is sent only to the base URL's host.
func (f *fetcher) get(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := f.checkURL(rawURL)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "fpverify/"+version)
	req.Header.Set("Accept", "application/json")
	if f.bearer != "" && strings.EqualFold(u.Host, f.base.Host) && u.Scheme == f.base.Scheme {
		req.Header.Set("Authorization", "Bearer "+f.bearer)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, incompletef("GET %s: %s", u.Redacted(), redactToken(err.Error(), f.bearer))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, incompletef("GET %s: %s", u.Redacted(), err.Error())
	}
	if len(body) > maxResponseBytes {
		return nil, incompletef("GET %s: the response is larger than %d bytes", u.Redacted(), maxResponseBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return body, incomplete(&httpStatusError{URL: u.Redacted(), Status: resp.StatusCode})
	}
	return body, nil
}

// httpStatusError is a reply other than 200.
type httpStatusError struct {
	URL    string
	Status int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("GET %s: HTTP %d", e.URL, e.Status)
}

func redactToken(text, token string) string {
	if token == "" {
		return text
	}
	return strings.ReplaceAll(text, token, "[token]")
}

// api fetches the log endpoint path with query and decodes the data of the
// envelope into out. A refusal by the server, like any other server or
// network problem, is an incompleteError.
func (f *fetcher) api(ctx context.Context, path string, query url.Values, out any) error {
	u := *f.base
	u.Path = f.base.Path + apiPrefix + path
	u.RawQuery = query.Encode()
	body, err := f.get(ctx, u.String())
	if err != nil {
		var status *httpStatusError
		if errors.As(err, &status) && len(body) > 0 {
			// The gateway's errors are envelopes too: report their message.
			if decodeErr := decodeAPIData(body, out); decodeErr != nil {
				var refused *errServerRefused
				if errors.As(decodeErr, &refused) {
					return incompletef("GET %s: HTTP %d: %s", u.Redacted(), status.Status, refused.Message)
				}
			}
		}
		return err
	}
	if err := decodeAPIData(body, out); err != nil {
		return incompletef("GET %s: %s", u.Redacted(), err.Error())
	}
	return nil
}

// queryOf builds a query from name/value pairs, leaving out empty values.
func queryOf(pairs ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			q.Set(pairs[i], pairs[i+1])
		}
	}
	return q
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
