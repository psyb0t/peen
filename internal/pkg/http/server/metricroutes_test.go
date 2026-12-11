package server

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	apispec "github.com/psyb0t/peen/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var pathParameter = regexp.MustCompile(`\{[^}]+\}`)

// Every operation the spec declares is counted under its own path template,
// so an operator can tell which one is slow or failing.
func TestEveryDeclaredOperationHasItsOwnMetricRoute(t *testing.T) {
	t.Parallel()

	spec, err := openapi3.NewLoader().LoadFromData(apispec.Spec)
	require.NoError(t, err)
	require.NotEmpty(t, spec.Paths.Map())

	seen := map[string]string{}

	for template, item := range spec.Paths.Map() {
		concrete := pathParameter.ReplaceAllString(template, "abc")

		for method := range item.Operations() {
			request := httptest.NewRequestWithContext(t.Context(), method,
				apiBaseURL+concrete, http.NoBody)

			route := metricRoute(request)

			assert.Equal(t, apiBaseURL+template, route,
				"%s %s", method, template)
			assert.NotEqual(t, metricRouteUnmatched, route)

			if previous, duplicate := seen[method+route]; duplicate {
				t.Errorf("%s %s shares a route with %s", method, template,
					previous)
			}

			seen[method+route] = template
		}
	}
}

func TestMetricRouteLabelsStayBounded(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		path   string
		want   string
	}{
		{"liveness", http.MethodGet, healthzPath, healthzPath},
		{"readiness", http.MethodGet, readyPath, readyPath},
		{"websocket", http.MethodGet, webSocketPath, webSocketPath},
		{"mcp", http.MethodPost, mcpBaseURL, mcpBaseURL},
		{"mcp subpath", http.MethodPost, mcpBaseURL + "/x/y", mcpBaseURL},
		{
			"openai", http.MethodPost, openAIBaseURL + "/chat/completions",
			openAIBaseURL,
		},
		{
			"undeclared api path", http.MethodGet, apiBaseURL + "/nope/123",
			metricRouteUnmatched,
		},
		{
			"undeclared method", http.MethodPatch, apiBaseURL + "/sessions",
			metricRouteUnmatched,
		},
		{
			"control surface", http.MethodGet, "/assets/app.js",
			metricRouteControlSurface,
		},
		{
			"control surface root", http.MethodGet, "/",
			metricRouteControlSurface,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(t.Context(),
				test.method, test.path, http.NoBody)

			assert.Equal(t, test.want, metricRoute(request))
		})
	}
}
