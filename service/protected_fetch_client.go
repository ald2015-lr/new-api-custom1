package service

import (
	"context"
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
		return nil, err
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
			return nil, err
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
