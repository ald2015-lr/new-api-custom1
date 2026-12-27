package common

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// EmailDomainPattern accepts ASCII letter-digit-hyphen labels only.
var EmailDomainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// ParseEmailDomains reads a list of email domains the way people type it:
// separated by commas, semicolons (Chinese ones too), spaces or lines, in any
// case, with or without the @. Addresses are compared with the domains exactly,
// so what cannot be one is returned apart, as it was typed.
func ParseEmailDomains(list string) (domains, unusable []string) {
	for _, entry := range strings.FieldsFunc(list, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",;，；、", r)
	}) {
		domain := strings.ToLower(strings.TrimPrefix(entry, "@"))
		switch {
		case !EmailDomainPattern.MatchString(domain):
			unusable = append(unusable, entry)
		case !slices.Contains(domains, domain):
			domains = append(domains, domain)
		}
	}
	return domains, unusable
}
