package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/system_setting"
)

type ssrfResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

type protectedFetchDialer struct {
	resolver      ssrfResolver
	dialContext   func(ctx context.Context, network, address string) (net.Conn, error)
	getProtection func() (*common.SSRFProtection, bool, error)
	// markRefusals wraps the address checks' refusals with
	// common.ErrFetchTargetRefused.
	markRefusals bool
}

type ssrfProtectedRoundTripper struct {
	resolver      ssrfResolver
	dialContext   func(ctx context.Context, network, address string) (net.Conn, error)
	getProtection func() (*common.SSRFProtection, bool, error)
	proxy         func(*http.Request) (*url.URL, error)
	// validateURL checks every request URL before it is sent; nil means the
	// admin fetch setting (ValidateSSRFProtectedFetchURL).
	validateURL func(string) error
	// strict marks the transport of NewStrictProtectedFetchHTTPClient: it
	// bounds the TLS handshake and never skips TLS verification.
	strict bool
	// markRefusals marks the transport of NewOriginLockedFetchHTTPClient:
	// its dialer wraps address refusals with common.ErrFetchTargetRefused.
	markRefusals bool

	mutex      sync.Mutex
	transports map[string]*http.Transport
}

// Policy of NewStrictProtectedFetchHTTPClient. It does not depend on the
// admin fetch setting.
const (
	strictFetchTLSHandshakeTimeout = 10 * time.Second
	strictFetchMaxRedirects        = 2
)

// strictFetchCredentialHeaders carry credentials in the protocols the
// strict client speaks. Go drops Authorization and Cookie only when a
// redirect leaves the domain and its subdomains, and never drops the
// vendor key headers, so the strict client drops all of them whenever a
// redirect changes the host.
var strictFetchCredentialHeaders = []string{"Authorization", "Cookie", "X-Api-Key", "X-Goog-Api-Key", "Api-Key"}

func currentFetchProtection() (*common.SSRFProtection, bool, error) {
	fetchSetting := system_setting.GetFetchSetting()
	if !fetchSetting.EnableSSRFProtection {
		return nil, false, nil
	}

	protection, err := common.NewSSRFProtectionFromFetchSetting(
		fetchSetting.AllowPrivateIp,
		fetchSetting.DomainFilterMode,
		fetchSetting.IpFilterMode,
		fetchSetting.DomainList,
		fetchSetting.IpList,
		fetchSetting.AllowedPorts,
		fetchSetting.ApplyIPFilterForDomain,
	)
	if err != nil {
		return nil, true, err
	}
	return protection, true, nil
}

func newProtectedFetchHTTPClient() *http.Client {
	return newProtectedFetchHTTPClientWithDialer(nil, nil, nil)
}

func newProtectedFetchHTTPClientWithDialer(resolver ssrfResolver, dialContext func(ctx context.Context, network, address string) (net.Conn, error), getProtection func() (*common.SSRFProtection, bool, error)) *http.Client {
	return newProtectedFetchHTTPClientWithProxy(resolver, dialContext, getProtection, http.ProxyFromEnvironment)
}

func newProtectedFetchHTTPClientWithProxy(resolver ssrfResolver, dialContext func(ctx context.Context, network, address string) (net.Conn, error), getProtection func() (*common.SSRFProtection, bool, error), proxy func(*http.Request) (*url.URL, error)) *http.Client {
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	if dialContext == nil {
		netDialer := &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}
		dialContext = netDialer.DialContext
	}
	if getProtection == nil {
		getProtection = currentFetchProtection
	}
	if proxy == nil {
		proxy = http.ProxyFromEnvironment
	}

	client := &http.Client{
		Transport: &ssrfProtectedRoundTripper{
			resolver:      resolver,
			dialContext:   dialContext,
			getProtection: getProtection,
			proxy:         proxy,
			transports:    make(map[string]*http.Transport),
		},
		CheckRedirect: checkProtectedFetchRedirect,
	}
	if common.RelayTimeout != 0 {
		client.Timeout = time.Duration(common.RelayTimeout) * time.Second
	}
	return client
}

// NewStrictProtectedFetchHTTPClient returns a client for requests to
// upstreams named by configuration or user input, such as fingerprint audit
// sources. Its policy is fixed and ignores the admin fetch setting, the
// proxy environment variables, RELAY_TIMEOUT and TLS_INSECURE_SKIP_VERIFY:
//   - https only, port 443 only, no credentials in the URL;
//   - every connection is dialed directly to an IP checked against the
//     private, loopback and reserved ranges (a name is resolved once and its
//     checked IP is the one dialed);
//   - at most 2 redirects, each checked the same way, with credential
//     headers dropped when a redirect changes the host;
//   - 10 s for the TLS handshake. There is no fixed request or
//     response-header timeout: a non-streamed generation sends its headers
//     only when it is done, so every caller bounds its requests with a
//     context deadline that fits them.
func NewStrictProtectedFetchHTTPClient() *http.Client {
	return newStrictProtectedFetchHTTPClient(nil, nil)
}

func newStrictProtectedFetchHTTPClient(resolver ssrfResolver, dialContext func(ctx context.Context, network, address string) (net.Conn, error)) *http.Client {
	client := newProtectedFetchHTTPClientWithProxy(resolver, dialContext, strictFetchProtection,
		func(*http.Request) (*url.URL, error) { return nil, nil })
	transport := client.Transport.(*ssrfProtectedRoundTripper)
	transport.validateURL = validateStrictFetchURL
	transport.strict = true
	client.CheckRedirect = checkStrictFetchRedirect
	// No fixed timeout, not even RELAY_TIMEOUT: the caller's context bounds
	// every request.
	client.Timeout = 0
	return client
}

// strictFetchProtection blocks private, loopback and reserved addresses and
// every port but 443, with no allow or block lists.
func strictFetchProtection() (*common.SSRFProtection, bool, error) {
	return &common.SSRFProtection{
		AllowPrivateIp:         false,
		DomainFilterMode:       false,
		IpFilterMode:           false,
		AllowedPorts:           []int{443},
		ApplyIPFilterForDomain: true,
	}, true, nil
}

// validateStrictFetchURL checks scheme, credentials, host and port without a
// DNS lookup; the resolved IPs are checked when the connection is dialed.
func validateStrictFetchURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL format: %v", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("unsupported protocol: %s (only https allowed)", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("credentials in the URL are not allowed")
	}
	port := 443
	if portText := u.Port(); portText != "" {
		port, err = strconv.Atoi(portText)
		if err != nil {
			return fmt.Errorf("invalid port: %s", portText)
		}
	}
	protection, _, _ := strictFetchProtection()
	return protection.ValidateNetworkTarget(u.Hostname(), port)
}

func checkStrictFetchRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > strictFetchMaxRedirects {
		return fmt.Errorf("stopped after %d redirects", strictFetchMaxRedirects)
	}
	if err := validateStrictFetchURL(req.URL.String()); err != nil {
		return fmt.Errorf("redirect to %s blocked: %w", req.URL.Host, err)
	}
	if len(via) > 0 && !strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) {
		for _, header := range strictFetchCredentialHeaders {
			req.Header.Del(header)
		}
	}
	return nil
}

// originLockedBlockedRanges stay unreachable for an origin-locked client that
// may reach private addresses: link-local (cloud metadata), unspecified and
// multicast addresses.
var originLockedBlockedRanges = []string{"169.254.0.0/16", "fe80::/10", "0.0.0.0/8", "::/128", "224.0.0.0/4", "ff00::/8"}

// NewOriginLockedFetchHTTPClient returns a client that reaches only origin
// (scheme, host and port compared exactly, host case-insensitively), such as
// the public API origin that fingerprint end-to-end audits call. Requests to
// any other origin are refused before any DNS lookup. It never uses an
// environment proxy, never follows redirects (a 3xx is returned as is),
// never skips TLS verification (TLS_INSECURE_SKIP_VERIFY does not apply),
// bounds the TLS handshake to 10 s, has no fixed timeout (callers set
// context deadlines) and dials only the IP it checked.
//
//   - allowPrivate=false, lab=false: https, port 443, a DNS host; every
//     resolved IP must be public (the strict policy).
//   - allowPrivate=true, lab=false: as above, but the host may resolve to
//     private, loopback or CGNAT addresses; link-local (169.254.0.0/16,
//     fe80::/10, so cloud metadata), unspecified (0.0.0.0/8, ::) and
//     multicast (224.0.0.0/4, ff00::/8) stay blocked.
//   - lab=true (implies allowPrivate): http or https, the origin's own
//     port, IP-literal hosts allowed. Link-local, unspecified and multicast
//     stay blocked here too, for IP-literal hosts and resolved addresses
//     alike.
//
// Refusals wrap common.ErrFetchTargetRefused.
func NewOriginLockedFetchHTTPClient(origin string, allowPrivate, lab bool) (*http.Client, error) {
	return newOriginLockedFetchHTTPClient(origin, allowPrivate, lab, nil, nil)
}

func newOriginLockedFetchHTTPClient(origin string, allowPrivate, lab bool, resolver ssrfResolver, dialContext func(ctx context.Context, network, address string) (net.Conn, error)) (*http.Client, error) {
	locked, err := parseLockedFetchOrigin(origin, lab)
	if err != nil {
		return nil, err
	}
	protection := &common.SSRFProtection{
		AllowPrivateIp:         allowPrivate || lab,
		IpFilterMode:           false,
		AllowedPorts:           []int{locked.port},
		ApplyIPFilterForDomain: true,
	}
	if protection.AllowPrivateIp {
		// With IpFilterMode false the list is a blacklist.
		protection.IpList = originLockedBlockedRanges
	}
	client := newProtectedFetchHTTPClientWithProxy(resolver, dialContext,
		func() (*common.SSRFProtection, bool, error) { return protection, true, nil },
		func(*http.Request) (*url.URL, error) { return nil, nil })
	transport := client.Transport.(*ssrfProtectedRoundTripper)
	transport.validateURL = func(rawURL string) error { return locked.check(rawURL, protection) }
	transport.strict = true
	transport.markRefusals = true
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Timeout = 0
	return client, nil
}

// lockedFetchOrigin is the one origin an origin-locked client reaches.
type lockedFetchOrigin struct {
	scheme string
	host   string
	port   int
}

// parseLockedFetchOrigin checks origin against the policy of
// NewOriginLockedFetchHTTPClient: a scheme and a host with no credentials,
// path, query or fragment; outside the lab, an https origin on port 443 of a
// DNS name that is not an IP literal or localhost.
func parseLockedFetchOrigin(origin string, lab bool) (lockedFetchOrigin, error) {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil {
		return lockedFetchOrigin{}, fmt.Errorf("invalid origin: %v", err)
	}
	if u.Opaque != "" || u.User != nil || u.Host == "" || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return lockedFetchOrigin{}, errors.New("an origin is a scheme and a host, without credentials, path, query or fragment")
	}
	locked := lockedFetchOrigin{scheme: strings.ToLower(u.Scheme), host: strings.ToLower(u.Hostname())}
	if locked.port, err = urlPort(u); err != nil {
		return lockedFetchOrigin{}, err
	}
	if lab {
		if locked.scheme != "http" && locked.scheme != "https" {
			return lockedFetchOrigin{}, fmt.Errorf("unsupported protocol: %s (only http/https allowed)", u.Scheme)
		}
		return locked, nil
	}
	switch {
	case locked.scheme != "https":
		return lockedFetchOrigin{}, fmt.Errorf("unsupported protocol: %s (only https allowed)", u.Scheme)
	case locked.port != 443:
		return lockedFetchOrigin{}, fmt.Errorf("port %d is not allowed", locked.port)
	case net.ParseIP(locked.host) != nil:
		return lockedFetchOrigin{}, errors.New("the origin host must be a DNS name, not an IP address")
	case locked.host == "localhost" || strings.HasSuffix(locked.host, ".localhost") || !strings.Contains(locked.host, "."):
		return lockedFetchOrigin{}, errors.New("the origin host must be a public DNS name")
	}
	return locked, nil
}

// check refuses rawURL unless it is on the locked origin and the protection
// allows its host and port.
func (o lockedFetchOrigin) check(rawURL string, protection *common.SSRFProtection) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: invalid URL format: %v", common.ErrFetchTargetRefused, err)
	}
	port, err := urlPort(u)
	if err != nil {
		return fmt.Errorf("%w: %v", common.ErrFetchTargetRefused, err)
	}
	if u.User != nil || !strings.EqualFold(u.Scheme, o.scheme) || !strings.EqualFold(u.Hostname(), o.host) || port != o.port {
		return fmt.Errorf("%w: %s://%s is not the origin %s://%s",
			common.ErrFetchTargetRefused, u.Scheme, u.Host, o.scheme, net.JoinHostPort(o.host, strconv.Itoa(o.port)))
	}
	if err := protection.ValidateNetworkTarget(u.Hostname(), port); err != nil {
		return fmt.Errorf("%w: %v", common.ErrFetchTargetRefused, err)
	}
	return nil
}

// urlPort is the port of u, or the default port of its scheme.
func urlPort(u *url.URL) (int, error) {
	portText := u.Port()
	if portText == "" {
		if strings.EqualFold(u.Scheme, "http") {
			return 80, nil
		}
		return 443, nil
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid port: %s", portText)
	}
	return port, nil
}

func (t *ssrfProtectedRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("invalid request")
	}
	validateURL := t.validateURL
	if validateURL == nil {
		validateURL = ValidateSSRFProtectedFetchURL
	}
	if err := validateURL(req.URL.String()); err != nil {
		return nil, err
	}

	proxyURL, err := t.proxy(req)
	if err != nil {
		return nil, err
	}
	return t.transportFor(proxyURL).RoundTrip(req)
}

func (t *ssrfProtectedRoundTripper) CloseIdleConnections() {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	for _, transport := range t.transports {
		transport.CloseIdleConnections()
	}
}

func (t *ssrfProtectedRoundTripper) transportFor(proxyURL *url.URL) *http.Transport {
	// 只按代理地址分组：代理来自环境变量，取值有限，map 有界；
	// 目标 origin 是用户可控输入，不能作为缓存 key。
	key := "direct"
	if proxyURL != nil {
		key = proxyURL.String()
	}
	t.mutex.Lock()
	defer t.mutex.Unlock()

	if transport, ok := t.transports[key]; ok {
		return transport
	}

	transport := t.newTransport(proxyURL)
	t.transports[key] = transport
	return transport
}

func (t *ssrfProtectedRoundTripper) newTransport(proxyURL *url.URL) *http.Transport {
	dialContext := t.dialContext
	proxyFunc := http.ProxyURL(proxyURL)
	if proxyURL == nil {
		protectedDialer := &protectedFetchDialer{
			resolver:      t.resolver,
			dialContext:   t.dialContext,
			getProtection: t.getProtection,
			markRefusals:  t.markRefusals,
		}
		dialContext = protectedDialer.DialContext
		proxyFunc = nil
	}

	transport := &http.Transport{
		MaxIdleConns:        common.RelayMaxIdleConns,
		MaxIdleConnsPerHost: common.RelayMaxIdleConnsPerHost,
		IdleConnTimeout:     time.Duration(common.RelayIdleConnTimeout) * time.Second,
		ForceAttemptHTTP2:   true,
		Proxy:               proxyFunc,
		DialContext:         dialContext,
	}
	if t.strict {
		transport.TLSHandshakeTimeout = strictFetchTLSHandshakeTimeout
	} else if common.TLSInsecureSkipVerify {
		transport.TLSClientConfig = common.InsecureTLSConfig.Clone()
	}
	return transport
}

func (d *protectedFetchDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	protection, enabled, err := d.getProtection()
	if err != nil {
		return nil, err
	}
	if !enabled {
		return d.dialContext(ctx, network, addr)
	}

	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("invalid dial address %s: %w", addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, fmt.Errorf("invalid port: %s", portText)
	}
	if err := protection.ValidateNetworkTarget(host, port); err != nil {
		return nil, d.refusal(err)
	}

	if ip := net.ParseIP(host); ip != nil {
		return d.dialContext(ctx, network, net.JoinHostPort(ip.String(), portText))
	}
	if !protection.ApplyIPFilterForDomain {
		return d.dialContext(ctx, network, addr)
	}

	resolved, err := d.resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("DNS resolution failed for %s: %v", host, err)
	}

	var candidateIPs []net.IP
	for _, ipAddr := range resolved {
		ip := ipAddr.IP
		if ip == nil || !networkAllowsIP(network, ip) {
			continue
		}
		if err := protection.ValidateResolvedIP(host, ip); err != nil {
			return nil, d.refusal(err)
		}
		candidateIPs = append(candidateIPs, ip)
	}

	var lastDialErr error
	for _, ip := range candidateIPs {
		conn, err := d.dialContext(ctx, network, net.JoinHostPort(ip.String(), portText))
		if err == nil {
			return conn, nil
		}
		lastDialErr = err
	}

	if lastDialErr != nil {
		return nil, lastDialErr
	}
	return nil, fmt.Errorf("DNS resolution for %s returned no usable IP addresses", host)
}

// refusal returns err, wrapped with common.ErrFetchTargetRefused when the
// dialer marks its refusals.
func (d *protectedFetchDialer) refusal(err error) error {
	if !d.markRefusals {
		return err
	}
	return fmt.Errorf("%w: %v", common.ErrFetchTargetRefused, err)
}

func networkAllowsIP(network string, ip net.IP) bool {
	switch network {
	case "tcp4":
		return ip.To4() != nil
	case "tcp6":
		return ip.To4() == nil
	default:
		return true
	}
}
