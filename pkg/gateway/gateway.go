// Package gateway is mini's single entry point: it routes /api/<service>/...
// to the in-process services the same way the platform ingress does.
package gateway

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Route maps a path prefix to an upstream address.
type Route struct {
	Prefix   string
	Upstream string // host:port
}

// DefaultRoutes lists the platform API prefixes mini serves with the bkn-safe
// stand-in.
func DefaultRoutes() []Route { return Routes(false) }

// Public routes each path, and everything under it, to upstream: how the
// platform's ingress opens a service's public API (its chart's ingress.paths).
func Public(upstream string, paths ...string) []Route {
	routes := make([]Route, 0, 2*len(paths))
	for _, p := range paths {
		routes = append(routes, Route{p, upstream}, Route{p + "/", upstream})
	}
	return routes
}

// legacyBKN is bkn-backend's old name, rewritten to /api/bkn-backend/.
const legacyBKN = "/api/ontology-manager/"

// Routes lists the paths mini serves. A prefix ending in "/" covers everything
// under it; any other is that one path. Each platform service opens only its
// public API versions, as the platform's ingress does: its internal routes
// (/in/..., /internal-v1/...) take the caller's identity from request headers
// instead of a token, and stay inside mini. With safe, sign-in and permissions
// are the platform's own bkn-safe and Hydra, and the gateway opens the paths
// the platform's gateway opens for them, no more: bkn-safe's other APIs take
// no token either.
func Routes(safe bool) []Route {
	var routes []Route
	for _, set := range [][]Route{
		Public("127.0.0.1:13015", "/api/bkn-backend/v1", "/api/bkn-backend/v2", legacyBKN+"v1", legacyBKN+"v2",
			"/api/ontology-query/v1", "/api/ontology-query/v2"),
		Public("127.0.0.1:13014", "/api/vega-backend/v1"),
		Public("127.0.0.1:30779", "/api/agent-retrieval/v1"),
		// In-app notifications: the user API only. The internal API
		// (/api/notify/in/v1) takes publishes without a token.
		Public(notifyUpstream, "/api/notify/v1"),
		// The model factory, as the platform opens it: the whole service.
		Public("127.0.0.1:9898", "/api/mf-model-api", "/api/mf-model-manager"),
		{{"/mini-oss/", "127.0.0.1:8095"}},
	} {
		routes = append(routes, set...)
	}
	if !safe {
		return append(routes, Route{"/api/safe/", safeUpstream})
	}
	for _, path := range safePaths {
		routes = append(routes, Route{path, safeUpstream}, Route{path + "/", safeUpstream})
	}
	for _, path := range hydraPaths {
		routes = append(routes, Route{path, hydraPublicUpstream})
	}
	return routes
}

const (
	safeUpstream        = "127.0.0.1:3000"
	hydraPublicUpstream = "127.0.0.1:4444"
	notifyUpstream      = "127.0.0.1:13024"
)

// safePaths are bkn-safe's pages and token-checked APIs, as the platform's
// gateway exposes them (bkn-safe chart, ingress.paths).
var safePaths = []string{
	"/login",
	"/sso/login",
	"/sso/callback",
	"/consent",
	"/device",
	"/change-password",
	"/api/safe/v1/auth/change-password",
	"/api/safe/v1/auth/token-exchange",
	"/api/safe/v1/admin",
	"/api/safe/v1/me",
	"/api/safe/v1/permission-requests",
	"/api/safe/v1/capabilities",
	"/api/safe/v1/oauth/register",
	"/.well-known/oauth-authorization-server",
	"/.well-known/oauth-protected-resource",
}

// hydraPaths are Hydra's public OAuth2 and OpenID Connect endpoints (bkn-safe
// chart, ingress.hydraPublicPaths).
var hydraPaths = []string{
	"/oauth2/",
	"/.well-known/openid-configuration",
	"/.well-known/jwks.json",
	"/userinfo",
}

// Options are what the gateway needs to know about how mini runs.
type Options struct {
	// Safe is true when mini runs the platform's sign-in and permissions.
	// Studio then signs the user in and asks bkn-safe what they may do.
	Safe bool
	// Shown are navigation keys to show although mini hides them, for a
	// build that also runs their services (an Enterprise mini runs BKN
	// project and Trace, for example).
	Shown []string
	// Permissions are added to the local user's when there is no sign-in,
	// for the modules such a build runs (the execution factory's, say).
	Permissions []string
	// Features are studio feature switches such a build sets.
	Features map[string]any
}

// forward sends a request to the in-process service at upstream (host:port).
//
// The services listen on loopback, and an MCP server there refuses a request
// whose Host is not loopback (mcp-go's DNS rebinding protection): every MCP
// client that reaches mini by another name. The gateway is what the clients
// reach and the services take a token, not the address, as proof of who calls; so
// an MCP endpoint is given its own address as Host, and the one the client
// used in X-Forwarded-Host (unless a proxy in front of mini set it), where an
// MCP server that names itself to the client looks. Other requests go on as
// they came.
func forward(upstream string) http.Handler {
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: upstream})
	proxy.FlushInterval = -1 // stream SSE / MCP responses immediately
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if isMCP(req.URL.Path) {
			if req.Header.Get("X-Forwarded-Host") == "" {
				req.Header.Set("X-Forwarded-Host", req.Host)
			}
			req.Host = upstream
		}
		proxy.ServeHTTP(w, req)
	})
}

// isMCP says whether path is an MCP endpoint: one of its segments is "mcp", as
// in /api/agent-retrieval/v1/mcp/ or /api/workshop/v1/mcp.
func isMCP(path string) bool {
	for _, segment := range strings.Split(path, "/") {
		if segment == "mcp" {
			return true
		}
	}
	return false
}

// Start serves the gateway on addr in a goroutine.
func Start(addr string, routes []Route, opts Options) {
	mux := http.NewServeMux()
	for _, r := range routes {
		proxy := forward(r.Upstream)
		if strings.HasPrefix(r.Prefix, legacyBKN) {
			mux.Handle(r.Prefix, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				req.URL.Path = "/api/bkn-backend/" + strings.TrimPrefix(req.URL.Path, legacyBKN)
				req.URL.RawPath = ""
				proxy.ServeHTTP(w, req)
			}))
			continue
		}
		mux.Handle(r.Prefix, proxy)
	}
	studioDir := os.Getenv("MINI_STUDIO_DIR")
	files := http.FileServer(http.Dir(studioDir))
	// Studio is built with base /studio/; its files live at the root of the dist dir.
	const studioBase = "/studio/"
	configJS := studioConfigJS(opts)
	studioConfig := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, configJS)
	}
	mux.HandleFunc("/config.js", studioConfig)
	mux.HandleFunc(studioBase+"config.js", studioConfig)
	mux.Handle(studioBase, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if studioDir == "" {
			http.Error(w, "studio not bundled", http.StatusNotFound)
			return
		}
		rel := filepath.Clean("/" + strings.TrimPrefix(r.URL.Path, studioBase))
		if info, err := os.Stat(filepath.Join(studioDir, rel)); err == nil && !info.IsDir() {
			http.StripPrefix(strings.TrimSuffix(studioBase, "/"), files).ServeHTTP(w, r)
			return
		}
		// Every other path is a client-side route.
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, filepath.Join(studioDir, "index.html"))
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			fmt.Fprintf(os.Stderr, "[gateway] no route: %s %s\n", r.Method, r.URL.RequestURI())
			http.Error(w, "openbkn mini: no service for "+r.URL.Path, http.StatusNotFound)
			return
		}
		if studioDir != "" && r.URL.Path == "/" {
			http.Redirect(w, r, studioBase, http.StatusFound)
			return
		}
		http.NotFound(w, r)
	})
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil {
			fmt.Fprintf(os.Stderr, "[mini] FATAL gateway on %s: %v\n", addr, err)
			os.Exit(1)
		}
	}()
}
