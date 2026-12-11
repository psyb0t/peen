package server

import (
	"net/http"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	legacyrouter "github.com/getkin/kin-openapi/routers/legacy"
	"github.com/psyb0t/aichteeteapee"
	"github.com/psyb0t/aichteeteapee/serbewr/middleware"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxscope"
	apispec "github.com/psyb0t/peen/api"
)

// specRouter routes a request to its OpenAPI operation. It is built once from
// the embedded spec, which both request validation and the metrics route
// label read.
//
//nolint:gochecknoglobals // Built once from the embedded spec, then read only.
var specRouter = sync.OnceValues(func() (routers.Router, error) {
	spec, err := openapi3.NewLoader().LoadFromData(apispec.Spec)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "load OpenAPI document")
	}

	router, err := legacyrouter.NewRouter(spec)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "build OpenAPI request router")
	}

	return router, nil
})

// specValidator validates every declared API request before it reaches the
// generated handler. Unknown paths pass through so ServeMux retains its normal
// 404 and 405 behavior.
func specValidator() (middleware.Middleware, error) {
	router, err := specRouter()
	if err != nil {
		return nil, err
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route, pathParams, routeErr := router.FindRoute(r)
			if routeErr != nil {
				next.ServeHTTP(w, r)

				return
			}

			validationErr := openapi3filter.ValidateRequest(
				r.Context(),
				&openapi3filter.RequestValidationInput{
					Request:    r,
					PathParams: pathParams,
					Route:      route,
					Options: &openapi3filter.Options{
						//nolint:lll // The kin-openapi callback is an upstream API name.
						AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
					},
				},
			)
			if validationErr == nil {
				next.ServeHTTP(w, r)

				return
			}

			ctxscope.GetLogger(r.Context()).Debug(
				"request rejected by spec validation",
				"status", http.StatusBadRequest,
				"err", validationErr,
			)
			writeAPIError(
				w,
				http.StatusBadRequest,
				aichteeteapee.ErrorCodeValidationFailed,
				validationFailureMessage,
			)
		})
	}, nil
}
