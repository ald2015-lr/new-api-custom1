package service

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type staticSSRFResolver map[string][]net.IPAddr

func (r staticSSRFResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	if ips, ok := r[host]; ok {
		return ips, nil
	}
	return nil, fmt.Errorf("unexpected lookup for %s", host)
}

func staticProtection(protection *common.SSRFProtection) func() (*common.SSRFProtection, bool, error) {
	return func() (*common.SSRFProtection, bool, error) {
		return protection, true, nil
	}
}

func testConn(t *testing.T) net.Conn {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		clientConn.Close()
		serverConn.Close()
	})
	return clientConn
}

func configureSSRFTestFetchSetting(t *testing.T) {
	t.Helper()
	fetchSetting := system_setting.GetFetchSetting()
	original := *fetchSetting
	t.Cleanup(func() {
		*fetchSetting = original
	})

	fetchSetting.EnableSSRFProtection = true
	fetchSetting.AllowPrivateIp = false
	fetchSetting.DomainFilterMode = false
	fetchSetting.IpFilterMode = false
	fetchSetting.DomainList = nil
	fetchSetting.IpList = nil
	fetchSetting.AllowedPorts = []string{"80", "443"}
	fetchSetting.ApplyIPFilterForDomain = true
}

func mustParseURL(t *testing.T, rawURL string) *url.URL {
	t.Helper()
	parsedURL, err := url.Parse(rawURL)
	require.NoError(t, err)
	return parsedURL
}

func TestProtectedFetchDialerRejectsPrivateReboundAddress(t *testing.T) {
	dialer := &protectedFetchDialer{
		resolver: staticSSRFResolver{
			"safe.example": {{IP: net.ParseIP("127.0.0.1")}},
		},
		dialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			t.Fatalf("dialContext should not be called for blocked address %s", address)
			return nil, nil
		},
		getProtection: staticProtection(&common.SSRFProtection{
			AllowPrivateIp:         false,
			DomainFilterMode:       false,
			IpFilterMode:           false,
			ApplyIPFilterForDomain: true,
		}),
	}

	conn, err := dialer.DialContext(context.Background(), "tcp", "safe.example:80")

	require.Error(t, err)
	require.Nil(t, conn)
	require.Contains(t, err.Error(), "private IP address not allowed")
}

func TestProtectedFetchDialerRejectsMixedResolvedIPs(t *testing.T) {
	var dialed []string
	dialer := &protectedFetchDialer{
		resolver: staticSSRFResolver{
			"safe.example": {
				{IP: net.ParseIP("10.0.0.1")},
				{IP: net.ParseIP("8.8.8.8")},
			},
		},
		dialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			return testConn(t), nil
		},
		getProtection: staticProtection(&common.SSRFProtection{
			AllowPrivateIp:         false,
			DomainFilterMode:       false,
			IpFilterMode:           false,
			ApplyIPFilterForDomain: true,
		}),
	}

	conn, err := dialer.DialContext(context.Background(), "tcp", "safe.example:443")
	require.Error(t, err)
	require.Nil(t, conn)

	require.Empty(t, dialed)
	require.Contains(t, err.Error(), "private IP address not allowed")
}

func TestProtectedFetchDialerDialsWhenAllResolvedIPsAllowed(t *testing.T) {
	var dialed []string
	dialer := &protectedFetchDialer{
		resolver: staticSSRFResolver{
			"safe.example": {
				{IP: net.ParseIP("8.8.8.8")},
				{IP: net.ParseIP("1.1.1.1")},
			},
		},
		dialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			return testConn(t), nil
		},
		getProtection: staticProtection(&common.SSRFProtection{
			AllowPrivateIp:         false,
			DomainFilterMode:       false,
			IpFilterMode:           false,
			ApplyIPFilterForDomain: true,
		}),
	}

	conn, err := dialer.DialContext(context.Background(), "tcp", "safe.example:443")
	require.NoError(t, err)
	require.NotNil(t, conn)

	require.Equal(t, []string{"8.8.8.8:443"}, dialed)
}

func TestProtectedFetchDialerAllowsPrivateIPWhenWhitelisted(t *testing.T) {
	var dialed []string
	dialer := &protectedFetchDialer{
		resolver: staticSSRFResolver{
			"internal.example": {{IP: net.ParseIP("10.1.2.3")}},
		},
		dialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			return testConn(t), nil
		},
		getProtection: staticProtection(&common.SSRFProtection{
			AllowPrivateIp:         true,
			DomainFilterMode:       false,
			IpFilterMode:           true,
			IpList:                 []string{"10.0.0.0/8"},
			ApplyIPFilterForDomain: true,
		}),
	}

	conn, err := dialer.DialContext(context.Background(), "tcp", "internal.example:80")
	require.NoError(t, err)
	require.NotNil(t, conn)

	require.Equal(t, []string{"10.1.2.3:80"}, dialed)
}

func TestProtectedFetchDialerSkipsResolvedIPCheckWhenDisabled(t *testing.T) {
	var dialed []string
	dialer := &protectedFetchDialer{
		resolver: staticSSRFResolver{},
		dialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			return testConn(t), nil
		},
		getProtection: staticProtection(&common.SSRFProtection{
			AllowPrivateIp:         false,
			DomainFilterMode:       false,
			IpFilterMode:           false,
			ApplyIPFilterForDomain: false,
		}),
	}

	conn, err := dialer.DialContext(context.Background(), "tcp", "safe.example:80")
	require.NoError(t, err)
	require.NotNil(t, conn)

	require.Equal(t, []string{"safe.example:80"}, dialed)
}

func TestGetSSRFProtectedHTTPClientFallsBackToDefaultClientWhenProtectionDisabled(t *testing.T) {
	fetchSetting := system_setting.GetFetchSetting()
	originalFetchSetting := *fetchSetting
	originalHTTPClient := httpClient
	originalProtectedClient := ssrfProtectedHTTPClient
	t.Cleanup(func() {
		*fetchSetting = originalFetchSetting
		httpClient = originalHTTPClient
		ssrfProtectedHTTPClient = originalProtectedClient
	})

	fetchSetting.EnableSSRFProtection = false
	expected := &http.Client{}
	httpClient = expected
	ssrfProtectedHTTPClient = &http.Client{}

	require.Same(t, expected, GetSSRFProtectedHTTPClient())
}

func TestProtectedFetchRoundTripperUsesConfiguredProxy(t *testing.T) {
	configureSSRFTestFetchSetting(t)
	proxyURL := mustParseURL(t, "http://127.0.0.1:3128")
	var dialed []string
	client := newProtectedFetchHTTPClientWithProxy(
		staticSSRFResolver{},
		func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			return nil, errors.New("stop after proxy dial")
		},
		staticProtection(&common.SSRFProtection{
			AllowPrivateIp:         false,
			DomainFilterMode:       false,
			IpFilterMode:           false,
			ApplyIPFilterForDomain: true,
		}),
		func(req *http.Request) (*url.URL, error) {
			return proxyURL, nil
		},
	)
	req, err := http.NewRequest(http.MethodGet, "http://93.184.216.34/resource", nil)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.Error(t, err)
	require.Nil(t, resp)
	require.Equal(t, []string{"127.0.0.1:3128"}, dialed)
}

func TestProtectedFetchRoundTripperRejectsPrivateTargetBeforeProxy(t *testing.T) {
	configureSSRFTestFetchSetting(t)
	proxyURL := mustParseURL(t, "http://127.0.0.1:3128")
	var dialed []string
	client := newProtectedFetchHTTPClientWithProxy(
		staticSSRFResolver{},
		func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			return nil, errors.New("proxy should not be dialed")
		},
		staticProtection(&common.SSRFProtection{
			AllowPrivateIp:         false,
			DomainFilterMode:       false,
			IpFilterMode:           false,
			ApplyIPFilterForDomain: true,
		}),
		func(req *http.Request) (*url.URL, error) {
			return proxyURL, nil
		},
	)
	req, err := http.NewRequest(http.MethodGet, "http://localhost/resource", nil)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.Error(t, err)
	require.Nil(t, resp)
	require.Contains(t, err.Error(), "private IP address not allowed")
	require.Empty(t, dialed)
}

func TestProtectedFetchRoundTripperNoProxyUsesProtectedDialer(t *testing.T) {
	configureSSRFTestFetchSetting(t)
	var dialed []string
	client := newProtectedFetchHTTPClientWithProxy(
		staticSSRFResolver{},
		func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			return nil, errors.New("unexpected direct dial")
		},
		staticProtection(&common.SSRFProtection{
			AllowPrivateIp:         false,
			DomainFilterMode:       false,
			IpFilterMode:           false,
			ApplyIPFilterForDomain: true,
		}),
		func(req *http.Request) (*url.URL, error) {
			return nil, nil
		},
	)
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/resource", nil)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.Error(t, err)
	require.Nil(t, resp)
	require.Contains(t, err.Error(), "private IP address not allowed")
	require.Empty(t, dialed)
}

func TestProtectedFetchRoundTripperReusesTransportPerProxy(t *testing.T) {
	client := newProtectedFetchHTTPClientWithDialer(nil, nil, nil)
	roundTripper, ok := client.Transport.(*ssrfProtectedRoundTripper)
	require.True(t, ok)

	direct := roundTripper.transportFor(nil)
	directAgain := roundTripper.transportFor(nil)
	proxied := roundTripper.transportFor(mustParseURL(t, "http://127.0.0.1:3128"))

	require.Same(t, direct, directAgain)
	require.NotSame(t, direct, proxied)
	require.True(t, direct.ForceAttemptHTTP2)
	require.False(t, direct.DisableKeepAlives)
}

// The strict client must apply its own policy whatever the admin fetch
// setting and the proxy environment say: here SSRF protection is switched
// off and a loopback proxy is configured, and neither may be used.
func TestStrictProtectedFetchClientRejectsUnsafeTargets(t *testing.T) {
	fetchSetting := system_setting.GetFetchSetting()
	original := *fetchSetting
	t.Cleanup(func() {
		*fetchSetting = original
	})
	fetchSetting.EnableSSRFProtection = false
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:3128")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:3128")
	t.Setenv("NO_PROXY", "")

	resolver := staticSSRFResolver{
		"api.example.com":      {{IP: net.ParseIP("93.184.215.14")}},
		"internal.example.com": {{IP: net.ParseIP("10.0.0.5")}},
		"mixed.example.com":    {{IP: net.ParseIP("93.184.215.14")}, {IP: net.ParseIP("127.0.0.1")}},
	}
	cases := []struct {
		name    string
		url     string
		wantErr string
		dialed  []string
	}{
		{name: "http is rejected", url: "http://api.example.com/v1/models", wantErr: "only https allowed"},
		{name: "port 8443 is rejected", url: "https://api.example.com:8443/v1/models", wantErr: "port 8443 is not allowed"},
		{name: "credentials in the URL are rejected", url: "https://user:secret@api.example.com/v1/models", wantErr: "credentials in the URL are not allowed"},
		{name: "loopback literal is rejected", url: "https://127.0.0.1/v1/models", wantErr: "private IP address not allowed"},
		{name: "name resolving to a private IP is rejected", url: "https://internal.example.com/v1/models", wantErr: "private IP address not allowed"},
		{name: "name resolving to any private IP is rejected", url: "https://mixed.example.com/v1/models", wantErr: "private IP address not allowed"},
		{name: "env proxy is ignored and the checked IP is dialed", url: "https://api.example.com/v1/models", wantErr: "dial recorded", dialed: []string{"93.184.215.14:443"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dialed []string
			client := newStrictProtectedFetchHTTPClient(resolver, func(ctx context.Context, network, address string) (net.Conn, error) {
				dialed = append(dialed, address)
				return nil, errors.New("dial recorded")
			})
			req, err := http.NewRequest(http.MethodGet, tc.url, nil)
			require.NoError(t, err)

			resp, err := client.Do(req)
			require.Error(t, err)
			require.Nil(t, resp)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.Equal(t, tc.dialed, dialed)
		})
	}
}

func TestStrictProtectedFetchClientRedirects(t *testing.T) {
	// /hop/N answers with N more redirects; /cross sends the client to
	// another host. Every response reports the key header it received.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cross" {
			http.Redirect(w, r, "https://other.example.com/hop/0", http.StatusFound)
			return
		}
		if r.URL.Path == "/insecure" {
			http.Redirect(w, r, "http://api.example.com/hop/0", http.StatusFound)
			return
		}
		left, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if left > 0 {
			http.Redirect(w, r, "/hop/"+strconv.Itoa(left-1), http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("key=" + r.Header.Get("X-Api-Key")))
	}))
	t.Cleanup(server.Close)

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	resolver := staticSSRFResolver{
		"api.example.com":   {{IP: net.ParseIP("93.184.215.14")}},
		"other.example.com": {{IP: net.ParseIP("93.184.215.15")}},
	}
	cases := []struct {
		name     string
		path     string
		wantErr  string
		wantBody string
		// untrusted keeps the client's own TLS settings, which do not trust
		// the test server's certificate, and sets TLS_INSECURE_SKIP_VERIFY.
		untrusted bool
	}{
		{name: "two redirects are followed", path: "/hop/2", wantBody: "key=test-key"},
		{name: "a third redirect is rejected", path: "/hop/3", wantErr: "stopped after 2 redirects"},
		{name: "a redirect to http is rejected", path: "/insecure", wantErr: "only https allowed"},
		{name: "a redirect to another host drops the key", path: "/cross", wantBody: "key="},
		{name: "an untrusted certificate is refused even with TLS_INSECURE_SKIP_VERIFY", path: "/hop/0",
			wantErr: "certificate signed by unknown authority", untrusted: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.untrusted {
				previous := common.TLSInsecureSkipVerify
				t.Cleanup(func() { common.TLSInsecureSkipVerify = previous })
				common.TLSInsecureSkipVerify = true
			}
			// Every public IP the client dials is routed to the test server.
			client := newStrictProtectedFetchHTTPClient(resolver, func(ctx context.Context, network, address string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, network, server.Listener.Addr().String())
			})
			roundTripper, ok := client.Transport.(*ssrfProtectedRoundTripper)
			require.True(t, ok)
			if !tc.untrusted {
				roundTripper.transportFor(nil).TLSClientConfig = &tls.Config{RootCAs: roots}
			}

			req, err := http.NewRequest(http.MethodGet, "https://api.example.com"+tc.path, nil)
			require.NoError(t, err)
			req.Header.Set("X-Api-Key", "test-key")

			resp, err := client.Do(req)
			if resp != nil {
				defer resp.Body.Close()
			}
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				if tc.untrusted {
					assert.Nil(t, resp, "the handshake failed before any response")
				}
				return
			}
			require.NoError(t, err)
			body := make([]byte, 64)
			n, _ := resp.Body.Read(body)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, tc.wantBody, string(body[:n]))
		})
	}
}

// The strict client has no fixed request or response-header timeout, not
// even RELAY_TIMEOUT: a non-streamed generation sends its headers only when
// it is done, so the caller's context deadline bounds every request. Only
// the TLS handshake keeps a fixed bound.
func TestStrictProtectedFetchClientTimeouts(t *testing.T) {
	previous := common.RelayTimeout
	t.Cleanup(func() {
		common.RelayTimeout = previous
	})
	common.RelayTimeout = 30

	client := NewStrictProtectedFetchHTTPClient()
	assert.Zero(t, client.Timeout)
	roundTripper, ok := client.Transport.(*ssrfProtectedRoundTripper)
	require.True(t, ok)
	transport := roundTripper.transportFor(nil)
	assert.Zero(t, transport.ResponseHeaderTimeout)
	assert.Equal(t, 10*time.Second, transport.TLSHandshakeTimeout)
}

// recordingSSRFResolver answers from a static table and records each lookup.
type recordingSSRFResolver struct {
	static  staticSSRFResolver
	lookups []string
}

func (r *recordingSSRFResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	r.lookups = append(r.lookups, host)
	return r.static.LookupIPAddr(ctx, host)
}

// TestOriginLockedFetchClient checks the client of fingerprint end-to-end
// audits under each network policy: only the locked origin is reached
// (other origins are refused before any lookup), resolved and literal
// addresses follow the policy with link-local, unspecified and multicast
// blocked everywhere, refusals are marked with common.ErrFetchTargetRefused,
// the environment proxy is ignored, redirects are returned unfollowed, an
// untrusted certificate fails even with TLS_INSECURE_SKIP_VERIFY on, and
// only the TLS handshake has a fixed timeout.
func TestOriginLockedFetchClient(t *testing.T) {
	type policy struct {
		origin       string
		allowPrivate bool
		lab          bool
	}
	public := policy{origin: "https://api.example.com"}
	private := policy{origin: "https://api.example.com", allowPrivate: true}
	lab := policy{origin: "http://127.0.0.1:3000", lab: true}
	resolves := func(host string, ips ...string) staticSSRFResolver {
		addrs := make([]net.IPAddr, 0, len(ips))
		for _, ip := range ips {
			addrs = append(addrs, net.IPAddr{IP: net.ParseIP(ip)})
		}
		return staticSSRFResolver{host: addrs}
	}
	cases := []struct {
		name     string
		policy   policy
		url      string
		resolver staticSSRFResolver
		proxyEnv bool
		refused  bool
		dialed   []string
		lookups  []string
	}{
		{name: "public origin resolving to a public IP", policy: public, url: "https://api.example.com/v1/models",
			resolver: resolves("api.example.com", "93.184.215.14"), dialed: []string{"93.184.215.14:443"}, lookups: []string{"api.example.com"}},
		{name: "host compared case-insensitively", policy: public, url: "https://API.Example.com/v1/models",
			resolver: resolves("API.Example.com", "93.184.215.14"), dialed: []string{"93.184.215.14:443"}, lookups: []string{"API.Example.com"}},
		{name: "public origin resolving to a private IP", policy: public, url: "https://api.example.com/v1/models",
			resolver: resolves("api.example.com", "10.0.0.5"), refused: true, lookups: []string{"api.example.com"}},
		{name: "public origin resolving to a public and a loopback IP", policy: public, url: "https://api.example.com/v1/models",
			resolver: resolves("api.example.com", "93.184.215.14", "127.0.0.1"), refused: true, lookups: []string{"api.example.com"}},
		{name: "another origin", policy: public, url: "https://other.example.com/v1/models",
			resolver: resolves("other.example.com", "93.184.215.14"), refused: true},
		{name: "http instead of https", policy: public, url: "http://api.example.com/v1/models",
			resolver: resolves("api.example.com", "93.184.215.14"), refused: true},
		{name: "another port", policy: public, url: "https://api.example.com:8443/v1/models",
			resolver: resolves("api.example.com", "93.184.215.14"), refused: true},
		{name: "credentials in the URL", policy: public, url: "https://user:secret@api.example.com/v1/models",
			resolver: resolves("api.example.com", "93.184.215.14"), refused: true},
		{name: "environment proxy ignored", policy: public, url: "https://api.example.com/v1/models", proxyEnv: true,
			resolver: resolves("api.example.com", "93.184.215.14"), dialed: []string{"93.184.215.14:443"}, lookups: []string{"api.example.com"}},
		{name: "private resolution to a private IP", policy: private, url: "https://api.example.com/v1/models",
			resolver: resolves("api.example.com", "10.0.0.5"), dialed: []string{"10.0.0.5:443"}, lookups: []string{"api.example.com"}},
		{name: "private resolution to loopback", policy: private, url: "https://api.example.com/v1/models",
			resolver: resolves("api.example.com", "127.0.0.1"), dialed: []string{"127.0.0.1:443"}, lookups: []string{"api.example.com"}},
		{name: "private resolution to cloud metadata", policy: private, url: "https://api.example.com/v1/models",
			resolver: resolves("api.example.com", "169.254.169.254"), refused: true, lookups: []string{"api.example.com"}},
		{name: "private resolution to the unspecified address", policy: private, url: "https://api.example.com/v1/models",
			resolver: resolves("api.example.com", "0.0.0.0"), refused: true, lookups: []string{"api.example.com"}},
		{name: "private resolution of another origin", policy: private, url: "https://other.example.com/v1/models",
			resolver: resolves("other.example.com", "10.0.0.5"), refused: true},
		{name: "lab origin", policy: lab, url: "http://127.0.0.1:3000/v1/models", dialed: []string{"127.0.0.1:3000"}},
		{name: "lab, another port", policy: lab, url: "http://127.0.0.1:3001/v1/models", refused: true},
		{name: "lab, another origin", policy: lab, url: "https://api.example.com/v1/models",
			resolver: resolves("api.example.com", "93.184.215.14"), refused: true},
		{name: "lab name resolving to cloud metadata", policy: policy{origin: "http://lab.test:3000", lab: true}, url: "http://lab.test:3000/v1/models",
			resolver: resolves("lab.test", "169.254.169.254"), refused: true, lookups: []string{"lab.test"}},
		{name: "lab name resolving to a private IP", policy: policy{origin: "http://lab.test:3000", lab: true}, url: "http://lab.test:3000/v1/models",
			resolver: resolves("lab.test", "10.0.0.7"), dialed: []string{"10.0.0.7:3000"}, lookups: []string{"lab.test"}},
		{name: "lab cloud metadata literal", policy: policy{origin: "http://169.254.169.254", lab: true}, url: "http://169.254.169.254/latest/meta-data", refused: true},
		{name: "lab multicast literal", policy: policy{origin: "http://[ff02::1]:3000", lab: true}, url: "http://[ff02::1]:3000/v1/models", refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.proxyEnv {
				t.Setenv("HTTPS_PROXY", "http://127.0.0.1:3128")
				t.Setenv("HTTP_PROXY", "http://127.0.0.1:3128")
				t.Setenv("NO_PROXY", "")
			}
			resolver := &recordingSSRFResolver{static: tc.resolver}
			var dialed []string
			client, err := newOriginLockedFetchHTTPClient(tc.policy.origin, tc.policy.allowPrivate, tc.policy.lab, resolver,
				func(ctx context.Context, network, address string) (net.Conn, error) {
					dialed = append(dialed, address)
					return nil, errors.New("dial recorded")
				})
			require.NoError(t, err)
			req, err := http.NewRequest(http.MethodGet, tc.url, nil)
			require.NoError(t, err)
			if tc.proxyEnv {
				// http.ProxyFromEnvironment reads the environment once per
				// process, so the dial alone cannot prove the proxy is
				// ignored: the client's own proxy decision must be none.
				proxyURL, err := client.Transport.(*ssrfProtectedRoundTripper).proxy(req)
				require.NoError(t, err)
				assert.Nil(t, proxyURL)
			}

			resp, err := client.Do(req)
			require.Error(t, err)
			require.Nil(t, resp)
			if tc.refused {
				assert.ErrorIs(t, err, common.ErrFetchTargetRefused)
			} else {
				assert.NotErrorIs(t, err, common.ErrFetchTargetRefused)
				assert.Contains(t, err.Error(), "dial recorded")
			}
			assert.Equal(t, tc.dialed, dialed)
			assert.Equal(t, tc.lookups, resolver.lookups)
		})
	}

	// A TLS server for the public origin: /redirect answers 302 to the same
	// origin; every other path answers 200.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/landing", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(server.Close)
	var hits []string
	tlsClient := func(t *testing.T, trusted bool) *http.Client {
		hits = nil
		client, err := newOriginLockedFetchHTTPClient("https://api.example.com", false, false,
			staticSSRFResolver{"api.example.com": {{IP: net.ParseIP("93.184.215.14")}}},
			func(ctx context.Context, network, address string) (net.Conn, error) {
				hits = append(hits, address)
				var dialer net.Dialer
				return dialer.DialContext(ctx, network, server.Listener.Addr().String())
			})
		require.NoError(t, err)
		if trusted {
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			roundTripper, ok := client.Transport.(*ssrfProtectedRoundTripper)
			require.True(t, ok)
			roundTripper.transportFor(nil).TLSClientConfig = &tls.Config{RootCAs: roots}
		}
		return client
	}
	t.Run("redirect returned, not followed", func(t *testing.T) {
		resp, err := tlsClient(t, true).Get("https://api.example.com/redirect")
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })
		assert.Equal(t, http.StatusFound, resp.StatusCode)
		assert.Equal(t, "/landing", resp.Header.Get("Location"))
		assert.Equal(t, []string{"93.184.215.14:443"}, hits)
	})
	t.Run("untrusted certificate with TLS_INSECURE_SKIP_VERIFY", func(t *testing.T) {
		previous := common.TLSInsecureSkipVerify
		t.Cleanup(func() { common.TLSInsecureSkipVerify = previous })
		common.TLSInsecureSkipVerify = true
		resp, err := tlsClient(t, false).Get("https://api.example.com/v1/models")
		require.Error(t, err)
		require.Nil(t, resp)
		assert.Contains(t, err.Error(), "certificate signed by unknown authority")
		assert.NotErrorIs(t, err, common.ErrFetchTargetRefused, "a handshake failure is a transport error")
	})

	constructor := []struct {
		origin       string
		allowPrivate bool
		lab          bool
		ok           bool
	}{
		{origin: "https://api.example.com", ok: true},
		{origin: "https://api.example.com/", ok: true},
		{origin: "https://API.Example.com:443", allowPrivate: true, ok: true},
		{origin: "http://127.0.0.1:3000", lab: true, ok: true},
		{origin: "https://lab.test:8443", lab: true, ok: true},
		{origin: "https://api.example.com/v1"},
		{origin: "https://user@api.example.com"},
		{origin: "https://api.example.com?x=1"},
		{origin: "https://api.example.com#top"},
		{origin: "https://93.184.215.14"},
		{origin: "https://[2001:db8::1]"},
		{origin: "https://localhost"},
		{origin: "https://api.localhost", allowPrivate: true},
		{origin: "https://intranet"},
		{origin: "http://api.example.com"},
		{origin: "https://api.example.com:8443"},
		{origin: "http://127.0.0.1:3000/v1", lab: true},
		{origin: "ftp://127.0.0.1", lab: true},
		{origin: "http://user:pass@127.0.0.1:3000", lab: true},
		{origin: "", lab: true},
	}
	for _, c := range constructor {
		client, err := NewOriginLockedFetchHTTPClient(c.origin, c.allowPrivate, c.lab)
		if c.ok {
			assert.NoError(t, err, c.origin)
			assert.NotNil(t, client, c.origin)
		} else {
			assert.Error(t, err, c.origin)
			assert.Nil(t, client, c.origin)
		}
	}

	previous := common.RelayTimeout
	t.Cleanup(func() { common.RelayTimeout = previous })
	common.RelayTimeout = 30
	client, err := NewOriginLockedFetchHTTPClient("https://api.example.com", false, false)
	require.NoError(t, err)
	assert.Zero(t, client.Timeout)
	assert.ErrorIs(t, client.CheckRedirect(nil, nil), http.ErrUseLastResponse)
	roundTripper, ok := client.Transport.(*ssrfProtectedRoundTripper)
	require.True(t, ok)
	transport := roundTripper.transportFor(nil)
	assert.Zero(t, transport.ResponseHeaderTimeout)
	assert.Equal(t, 10*time.Second, transport.TLSHandshakeTimeout)
	assert.Nil(t, transport.TLSClientConfig, "never the insecure configuration")
}
