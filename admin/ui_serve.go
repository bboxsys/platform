package admin

import (
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bboxsys/platform/server"
)

// ServeUI makes the admin server host a single-page application from fsys
// on the same origin as the API. Call before Start. Requests that match no
// API route and no static file fall back to index.html so client-side
// routing works; under /api/ they answer 404 with a JSON error.
func (adminServer *AdminServer) ServeUI(fsys fs.FS) {
	adminServer.uiFS = fsys
}

// Branding lets a host application present the shared admin console under its
// own name and mark. It is served unauthenticated so the SPA can render the
// correct brand before a session exists.
type Branding struct {
	Name    string `json:"name"`
	LogoURL string `json:"logoUrl,omitempty"`
	// Brand names a @bboxsys/ui preset ("blue", the default, or "orange") the
	// console applies on top of its stylesheet, so the host's accent carries
	// into the console rather than the kit default.
	Brand string `json:"brand,omitempty"`
	// CSS is a stylesheet the console injects after its own, for a host whose
	// brand is not a kit preset: the same :root / .dark token block the host's
	// SPA imports, nothing else (no fonts by relative URL; they would resolve
	// against the console's origin).
	CSS string `json:"css,omitempty"`
}

// BrandTokensFile is the stylesheet @bboxsys/ui's brandTokens() Vite plugin
// writes into a product SPA's build output: the :root and .dark brand token
// blocks of the SPA's src/brand.css, and nothing else. HostBranding reads it
// from the embedded SPA so the console paints in the product's brand.
const BrandTokensFile = "brand-tokens.css"

// HostBranding is what a product that embeds the admin console gives it:
// the name and mark for the sidebar, and the brand as either a kit preset or
// the product's own token block. Metadata turns it into the branding_* keys
// NewAdminServer reads, so a host writes
//
//	md := admin.HostBranding{Name: "Acme", LogoSVG: logo, UI: acmevue.UIFS()}.Metadata()
//
// and merges md into its ServerOptions.Metadata.
type HostBranding struct {
	// Name is the product name shown as "{Name} Admin". Required.
	Name string
	// LogoURL is the mark's URL. Prefer LogoSVG: an inline data URI works on
	// every origin the console is served from.
	LogoURL string
	// LogoSVG is the product's mark, inlined as a data URI when LogoURL is
	// empty.
	LogoSVG []byte
	// Brand names a @bboxsys/ui preset ("blue", "orange") for a product that
	// uses one. Ignored when a token block is found.
	Brand string
	// UI is the product's built SPA (the fs.FS it serves); BrandTokensFile
	// is read from its root when present. A SPA built without the
	// brandTokens() plugin has none, and the preset or default applies.
	UI fs.FS
	// CSS is an explicit token block, taking precedence over UI.
	CSS string
}

// Metadata returns the branding_* metadata entries for ServerOptions. Only
// set entries are returned, so merging it never clears a host's own value.
func (b HostBranding) Metadata() map[string]interface{} {
	md := map[string]interface{}{}
	if b.Name != "" {
		md["branding_name"] = b.Name
	}
	switch {
	case b.LogoURL != "":
		md["branding_logo_url"] = b.LogoURL
	case len(b.LogoSVG) > 0:
		md["branding_logo_url"] = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(b.LogoSVG)
	}
	css := b.CSS
	if css == "" && b.UI != nil {
		if data, err := fs.ReadFile(b.UI, BrandTokensFile); err == nil {
			css = string(data)
		}
	}
	if strings.TrimSpace(css) != "" {
		md["branding_css"] = css
	} else if b.Brand != "" {
		md["branding_brand"] = b.Brand
	}
	return md
}

// consoleOrigins are the https and wss origins of the stored endpoint map:
// what the console's document may connect to besides its own origin.
func (adminServer *AdminServer) consoleOrigins() []string {
	endpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		return nil
	}
	urls := make([]string, 0, len(endpoints))
	for _, e := range endpoints {
		urls = append(urls, e.URL)
	}
	return server.EndpointOrigins(urls)
}

// console wraps a handler of the console's own routes with its headers
// (server.ConsoleHeaders), the origins read from the endpoint map on each
// request.
func (adminServer *AdminServer) console(h http.Handler) http.Handler {
	return server.ConsoleHeaders(h, adminServer.consoleOrigins)
}

func (adminServer *AdminServer) addUIHandlers() {
	adminServer.Router.Handle("/serviceendpoints/", adminServer.console(http.HandlerFunc(adminServer.serviceEndpointsBootstrap))).Methods("GET")
	adminServer.Router.Handle("/branding/", adminServer.console(http.HandlerFunc(adminServer.brandingBootstrap))).Methods("GET")
	if adminServer.uiFS == nil {
		adminServer.Router.Handle("/", adminServer.console(server.EndpointNotImplemented)).Methods("GET")
		return
	}
	if h := hostFavicon(adminServer.branding.LogoURL); h != nil {
		adminServer.Router.Handle("/favicon.svg", h).Methods("GET", "HEAD")
	}
	// Serve the SPA (static assets + index.html fallback) ONLY as the
	// NotFoundHandler. A greedy PathPrefix("/") GET route would be matched
	// before API GET routes registered later (gorilla/mux matches in
	// registration order, and addUIHandlers runs mid-AddHandlers), so it would
	// return index.html for API calls like GET /api/v1/login. SPAHandler already
	// serves assets, answers 404 under /api/ and falls back to index.html for
	// any other unknown path, so the
	// NotFoundHandler alone is sufficient and never shadows an API route.
	adminServer.Router.NotFoundHandler = adminServer.console(server.SPAHandler(adminServer.uiFS))
}

// serviceEndpointsBootstrap is unauthenticated: the SPA needs the endpoint
// map before it has a session. Only kinds and URLs are exposed.
func (adminServer *AdminServer) serviceEndpointsBootstrap(w http.ResponseWriter, r *http.Request) {
	endpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		endpoints = map[string]ServiceEndpoint{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(endpoints)
}

// brandingBootstrap is unauthenticated: the SPA needs the brand name and mark
// before it has a session so the login screen renders correctly.
func (adminServer *AdminServer) brandingBootstrap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(adminServer.branding)
}

// hostFavicon serves the host's mark at /favicon.svg, the icon index.html
// links, so the browser tab shows the product and not the platform. A data
// URI (what HostBranding.Metadata makes of LogoSVG) is decoded and served;
// any other URL is a redirect to it. Nil without a host logo: the SPA's own
// favicon.svg is served as before.
func hostFavicon(logoURL string) http.Handler {
	if logoURL == "" || logoURL == "/favicon.svg" {
		return nil
	}
	if !strings.HasPrefix(logoURL, "data:") {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			http.Redirect(w, r, logoURL, http.StatusFound)
		})
	}
	ctype, data, ok := decodeDataURI(logoURL)
	if !ok {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		// Like the SPA's own favicon: revalidate, so a new mark shows on
		// the next load.
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// An SVG opened on its own runs as a document of this origin.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			w.Write(data)
		}
	})
}

// decodeDataURI decodes "data:[<mediatype>][;base64],<data>". The media type
// defaults to image/svg+xml, the only kind HostBranding makes.
func decodeDataURI(uri string) (ctype string, data []byte, ok bool) {
	meta, payload, found := strings.Cut(strings.TrimPrefix(uri, "data:"), ",")
	if !found {
		return "", nil, false
	}
	base64Encoded := false
	if strings.HasSuffix(meta, ";base64") {
		base64Encoded = true
		meta = strings.TrimSuffix(meta, ";base64")
	}
	ctype = meta
	if ctype == "" || strings.HasPrefix(ctype, ";") {
		ctype = "image/svg+xml" + ctype
	}
	if !strings.HasPrefix(ctype, "image/") {
		return "", nil, false
	}
	if base64Encoded {
		decoded, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			return "", nil, false
		}
		return ctype, decoded, true
	}
	decoded, err := url.PathUnescape(payload)
	if err != nil {
		return "", nil, false
	}
	return ctype, []byte(decoded), true
}
