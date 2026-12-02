// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/api4/api.go. Proctor applies its own
// immutable route catalog, typed authentication policies, and Problem Details
// boundary.

package route

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
)

// API is the sealed route catalog served as one http.Handler; nothing can be
// registered after New.
type API struct {
	handler                 http.Handler
	router                  *mux.Router
	authenticator           Authenticator
	logger                  *logging.Logger
	metrics                 Metrics
	localizer               Localizer
	cookies                 Cookies
	browserRequests         browserRequestPolicy
	recentAuthenticationTTL time.Duration
	currentRecentTTL        func() time.Duration
	now                     func() time.Time
	apiPrefix               string
	routes                  []Entry
	routeMatchers           []routeMatcher
	maxBodyBytes            int64
	problemDocumentation    string
	transferDeadlines       transferDeadlines
	middleware              middlewarePolicy
}

// Settings configures New. Ports left nil are not used.
type Settings struct {
	Logger    *logging.Logger
	Metrics   Metrics
	Tracing   Tracing
	Localizer Localizer
	// PublicURL is the installation's public origin. It decides whether
	// cookies are Secure and which Origin an unsafe browser request may carry.
	PublicURL string
	// DocumentationURL is the installation's documentation site. Problem
	// Details link each error to <DocumentationURL>/problems/<code>; empty
	// sends type "about:blank".
	DocumentationURL string
	// MaxBodyBytes is the request body limit of an endpoint that declares
	// none.
	MaxBodyBytes int64
	// ReadTimeout and WriteTimeout repeat the server-wide connection
	// deadlines, which streaming transfer routes extend by their declared
	// size. Zero leaves the deadline unchanged.
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	// TrustedProxies lists reverse-proxy peers whose X-Forwarded-For and
	// X-Request-ID headers are accepted. Empty trusts no peer.
	TrustedProxies []netip.Prefix
	// RecentAuthenticationTTL is how long ago a principal may have
	// authenticated and still satisfy a "recent" requirement.
	RecentAuthenticationTTL        time.Duration
	CurrentRecentAuthenticationTTL func() time.Duration
	// Now is the clock that decides whether an authentication is recent; nil
	// means time.Now.
	Now func() time.Time
}

// New compiles the resources into the sealed catalog. It fails on an invalid
// setting, an untranslatable kernel message, or an invalid or ambiguous route
// declaration.
func New(settings Settings, authenticator Authenticator, resources ...Resource) (*API, error) {
	if settings.Logger == nil {
		return nil, errors.New("logger is required")
	}
	if settings.Localizer == nil {
		return nil, errors.New("localizer is required")
	}
	if err := ValidateLocalization(settings.Localizer, LocalizationDefinitions()); err != nil {
		return nil, err
	}
	if settings.MaxBodyBytes <= 0 {
		return nil, errors.New("maximum body size must be greater than zero")
	}
	if settings.RecentAuthenticationTTL <= 0 {
		return nil, errors.New("recent authentication TTL must be greater than zero")
	}
	problemDocumentation, err := problemDocumentationBase(settings.DocumentationURL)
	if err != nil {
		return nil, err
	}
	cookies, err := NewCookies(settings.PublicURL)
	if err != nil {
		return nil, fmt.Errorf("configure browser cookies: %w", err)
	}
	browserRequests, err := newBrowserRequestPolicy(settings.PublicURL)
	if err != nil {
		return nil, fmt.Errorf("configure browser request policy: %w", err)
	}
	now := settings.Now
	if now == nil {
		now = time.Now
	}

	api := &API{
		authenticator:           authenticator,
		logger:                  settings.Logger,
		metrics:                 settings.Metrics,
		localizer:               settings.Localizer,
		cookies:                 cookies,
		browserRequests:         browserRequests,
		recentAuthenticationTTL: settings.RecentAuthenticationTTL, currentRecentTTL: settings.CurrentRecentAuthenticationTTL,
		now:                  now,
		maxBodyBytes:         settings.MaxBodyBytes,
		problemDocumentation: problemDocumentation,
		transferDeadlines:    newTransferDeadlines(settings.ReadTimeout, settings.WriteTimeout),
		middleware: middlewarePolicy{
			trustedProxies: trustedProxies(slices.Clone(settings.TrustedProxies)),
			tracing:        settings.Tracing,
		},
	}
	if err := api.compileRoutes(model.APIURLSuffix, settings.MaxBodyBytes, resources...); err != nil {
		return nil, err
	}
	return api, nil
}

// ServeHTTP negotiates the locale from Accept-Language, then dispatches.
func (a *API) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	a.handler.ServeHTTP(writer, a.prepare(request))
}

// NotFoundHandler answers not_found for a path a sibling browser module owns
// but cannot serve, with the API's security headers and request logging.
func (a *API) NotFoundHandler() http.Handler {
	handler := withMiddleware(http.HandlerFunc(a.handleNotFound), a.logger, a.middleware)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		handler.ServeHTTP(writer, a.prepare(request))
	})
}

// MethodNotAllowedHandler answers an unsupported method on a sibling browser
// module's path with method_not_allowed Problem Details and the given Allow
// methods.
func (a *API) MethodNotAllowedHandler(allowed ...string) http.Handler {
	allow := strings.Join(allowed, ", ")
	handler := withMiddleware(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Allow", allow)
		a.writeMethodNotAllowed(writer, request)
	}), a.logger, a.middleware)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		handler.ServeHTTP(writer, a.prepare(request))
	})
}

// Routes returns a copy of the catalog sorted by path then method; changing
// it does not change dispatch.
func (a *API) Routes() []Entry {
	routes := make([]Entry, len(a.routes))
	for index, route := range a.routes {
		routes[index] = route
		routes[index].ErrorCodes = append([]string(nil), route.ErrorCodes...)
	}
	return routes
}

func (a *API) serveRoutes(writer http.ResponseWriter, request *http.Request) {
	match := &mux.RouteMatch{}
	if !a.router.Match(request, match) {
		if a.metrics != nil {
			method := boundedHTTPMethod(request.Method)
			recorder, observation := beginRequestMetrics(writer, request, a.metrics, "unmatched", method)
			defer observation.finish(0)
			writer = recorder
		}
		if len(a.allowedMethods(request)) != 0 {
			a.handleMethodNotAllowed(writer, request)
			return
		}
		a.handleNotFound(writer, request)
		return
	}
	a.router.ServeHTTP(writer, request)
}

func boundedHTTPMethod(method string) string {
	switch method {
	case http.MethodConnect,
		http.MethodDelete,
		http.MethodGet,
		http.MethodHead,
		http.MethodOptions,
		http.MethodPatch,
		http.MethodPost,
		http.MethodPut,
		http.MethodTrace:
		return method
	default:
		return "OTHER"
	}
}

// Close is a no-op; the API owns no connection or goroutine.
func (a *API) Close() error {
	// The WebSocket transport used for upgrades is borrowed; the runtime
	// closes it.
	return nil
}

func (a *API) handleNotFound(writer http.ResponseWriter, request *http.Request) {
	title, detail := localizedProblemPresentation(request, http.StatusNotFound)
	writeProblem(writer, Problem{
		Type:      ProblemType(request, routeNotFoundCode),
		Title:     title,
		Status:    http.StatusNotFound,
		Detail:    detail,
		Instance:  request.URL.Path,
		Code:      routeNotFoundCode,
		RequestID: RequestID(request.Context()),
	})
}

func (a *API) handleMethodNotAllowed(writer http.ResponseWriter, request *http.Request) {
	if methods := a.allowedMethods(request); len(methods) != 0 {
		writer.Header().Set("Allow", strings.Join(methods, ", "))
	}
	a.writeMethodNotAllowed(writer, request)
}

func (a *API) writeMethodNotAllowed(writer http.ResponseWriter, request *http.Request) {
	title, detail := ProblemPresentation(request, "method_not_allowed")
	writeProblem(writer, Problem{
		Type:      ProblemType(request, routeMethodNotAllowedCode),
		Title:     title,
		Status:    http.StatusMethodNotAllowed,
		Detail:    detail,
		Instance:  request.URL.Path,
		Code:      routeMethodNotAllowedCode,
		RequestID: RequestID(request.Context()),
	})
}

func (a *API) allowedMethods(request *http.Request) []string {
	allowed := make(map[string]struct{})
	for _, matcher := range a.routeMatchers {
		if matcher.serves(request.URL.Path) {
			allowed[matcher.route.Method] = struct{}{}
		}
	}
	methods := make([]string, 0, len(allowed))
	for method := range allowed {
		methods = append(methods, method)
	}
	sort.Strings(methods)
	return methods
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	if writer.Header().Get("Cache-Control") == "" {
		writer.Header().Set("Cache-Control", "no-store")
	}
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

// Authenticator returns the authenticator New was given. Only the httpapi
// tests call it.
func (a *API) Authenticator() Authenticator { return a.authenticator }

func (a *API) recentTTL() time.Duration {
	if a.currentRecentTTL != nil {
		return a.currentRecentTTL()
	}
	return a.recentAuthenticationTTL
}
