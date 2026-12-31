package oauth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The ordering operators of an access policy refuse a user whose field has no
// order with the configured value, as when the provider leaves the field out.
func TestGenericOAuthAccessPolicyOrderingFailsClosed(t *testing.T) {
	var userInfo string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, userInfo)
	}))
	t.Cleanup(server.Close)
	signIn := func(policy string) error {
		provider := NewGenericOAuthProvider(&model.CustomOAuthProvider{Slug: "acme", Name: "Acme",
			UserInfoEndpoint: server.URL, UserIdField: "id", AccessPolicy: policy})
		_, err := provider.GetUserInfo(context.Background(), &OAuthToken{AccessToken: "token"})
		return err
	}
	deniedError := &AccessDeniedError{}

	above, below, equal := []string{"gt", "gte"}, []string{"lt", "lte"}, []string{"gte", "lte"}
	for _, tc := range []struct {
		name, userInfo, value string
		met                   []string
	}{
		{"missing field", `{"id":1}`, `2`, nil},
		{"null field", `{"id":1,"level":null}`, `2`, nil},
		{"text against a number", `{"id":1,"level":"unknown"}`, `2`, nil},
		{"boolean against a number", `{"id":1,"level":true}`, `2`, nil},
		{"list against a number", `{"id":1,"level":[3]}`, `2`, nil},
		{"object against a number", `{"id":1,"level":{"value":3}}`, `2`, nil},
		{"NaN text against a number", `{"id":1,"level":"NaN"}`, `2`, nil},
		{"infinity text against a number", `{"id":1,"level":"Infinity"}`, `2`, nil},
		{"missing field against null", `{"id":1}`, `null`, nil},
		{"missing field against a date", `{"id":1}`, `"2024-01-31"`, nil},
		{"blank text against a date", `{"id":1,"level":" "}`, `"2024-01-31"`, nil},
		{"number against a date", `{"id":1,"level":3}`, `"2024-01-31"`, nil},
		{"date against a number", `{"id":1,"level":"2024-01-31"}`, `2`, nil},
		{"higher number", `{"id":1,"level":3}`, `2`, above},
		{"same number", `{"id":1,"level":2}`, `2`, equal},
		{"lower number", `{"id":1,"level":1}`, `2`, below},
		{"number in text", `{"id":1,"level":"10"}`, `9`, above},
		{"numbers in text", `{"id":1,"level":"9"}`, `"10"`, below},
		{"later date", `{"id":1,"level":"2024-05-01"}`, `"2024-01-31"`, above},
		{"same date", `{"id":1,"level":"2024-01-31"}`, `"2024-01-31"`, equal},
		{"earlier date", `{"id":1,"level":"2023-12-01"}`, `"2024-01-31"`, below},
		{"date before a bare year", `{"id":1,"level":"2023-05-01T10:00:00Z"}`, `"2024"`, below},
		{"date within a bare year", `{"id":1,"level":"2024-05-01"}`, `"2024"`, above},
		{"bare year before a date", `{"id":1,"level":"2023"}`, `"2024-01-31"`, below},
		{"same bare year", `{"id":1,"level":"2024"}`, `"2024"`, equal},
		{"text against a bare year", `{"id":1,"level":"unknown"}`, `"2024"`, nil},
		{"blank text against a bare year", `{"id":1,"level":""}`, `"2024"`, nil},
		{"null against a bare year", `{"id":1,"level":null}`, `"2024"`, nil},
		{"date against a year in a number", `{"id":1,"level":"2023-05-01"}`, `2024`, nil},
		{"year in a number against a date", `{"id":1,"level":2023}`, `"2024-01-31"`, nil},
		{"date against a five-digit number in text", `{"id":1,"level":"2023-05-01"}`, `"20240"`, nil},
		{"version against a number in text", `{"id":1,"level":"1.2.3"}`, `"1.2"`, nil},
	} {
		userInfo = tc.userInfo
		for _, op := range []string{"gt", "gte", "lt", "lte"} {
			err := signIn(fmt.Sprintf(`{"conditions":[{"field":"level","op":%q,"value":%s}]}`, op, tc.value))
			if slices.Contains(tc.met, op) {
				assert.NoError(t, err, "%s: %s", tc.name, op)
			} else {
				assert.ErrorAs(t, err, &deniedError, "%s: %s", tc.name, op)
			}
		}
	}

	// The template the settings page offers.
	const levelAndActive = `{"logic":"and","conditions":[{"field":"trust_level","op":"gte","value":2},{"field":"active","op":"eq","value":true}]}`
	userInfo = `{"id":1,"active":true}`
	require.ErrorAs(t, signIn(levelAndActive), &deniedError)
	userInfo = `{"id":1,"active":true,"trust_level":2}`
	require.NoError(t, signIn(levelAndActive))
	userInfo = `{"id":1,"active":false,"trust_level":3}`
	require.ErrorAs(t, signIn(levelAndActive), &deniedError)
}
