package common

import (
	"net/netip"
	"slices"
)

// cloudflareRanges are the addresses from which Cloudflare passes on the
// requests of its visitors, as published on https://www.cloudflare.com/ips/
// (list of 2023-09-28, still in use in December 2026; also at
// https://api.cloudflare.com/client/v4/ips). When Cloudflare adds a range,
// visitors that come through it are recorded with Cloudflare's own address
// until the range stands here.
var cloudflareRanges = []netip.Prefix{
	netip.MustParsePrefix("103.21.244.0/22"),
	netip.MustParsePrefix("103.22.200.0/22"),
	netip.MustParsePrefix("103.31.4.0/22"),
	netip.MustParsePrefix("104.16.0.0/13"),
	netip.MustParsePrefix("104.24.0.0/14"),
	netip.MustParsePrefix("108.162.192.0/18"),
	netip.MustParsePrefix("131.0.72.0/22"),
	netip.MustParsePrefix("141.101.64.0/18"),
	netip.MustParsePrefix("162.158.0.0/15"),
	netip.MustParsePrefix("172.64.0.0/13"),
	netip.MustParsePrefix("173.245.48.0/20"),
	netip.MustParsePrefix("188.114.96.0/20"),
	netip.MustParsePrefix("190.93.240.0/20"),
	netip.MustParsePrefix("197.234.240.0/22"),
	netip.MustParsePrefix("198.41.128.0/17"),
	netip.MustParsePrefix("2400:cb00::/32"),
	netip.MustParsePrefix("2405:8100::/32"),
	netip.MustParsePrefix("2405:b500::/32"),
	netip.MustParsePrefix("2606:4700::/32"),
	netip.MustParsePrefix("2803:f800::/32"),
	netip.MustParsePrefix("2a06:98c0::/29"),
	netip.MustParsePrefix("2c0f:f248::/32"),
}

// IsCloudflareIP reports whether ip is one of Cloudflare's own addresses.
func IsCloudflareIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return slices.ContainsFunc(cloudflareRanges, func(r netip.Prefix) bool { return r.Contains(ip) })
}
