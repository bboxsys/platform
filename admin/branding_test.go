package admin

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/bboxsys/platform/server"
)

func TestHostBrandingMetadata(t *testing.T) {
	logo := []byte("<svg/>")
	tokens := ":root {\n  --brand-hue: 155;\n}\n"
	withTokens := fstest.MapFS{BrandTokensFile: {Data: []byte(tokens)}, "index.html": {Data: []byte("<html>")}}
	withoutTokens := fstest.MapFS{"index.html": {Data: []byte("<html>")}}

	t.Run("reads the token block from the embedded SPA", func(t *testing.T) {
		md := HostBranding{Name: "Acme", LogoSVG: logo, UI: withTokens, Brand: "blue"}.Metadata()
		if md["branding_name"] != "Acme" {
			t.Errorf("name: %v", md["branding_name"])
		}
		want := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(logo)
		if md["branding_logo_url"] != want {
			t.Errorf("logo: %v", md["branding_logo_url"])
		}
		if md["branding_css"] != tokens {
			t.Errorf("css: %q", md["branding_css"])
		}
		if _, ok := md["branding_brand"]; ok {
			t.Errorf("a token block should replace the preset, got %v", md["branding_brand"])
		}
	})

	t.Run("falls back to the preset without a token block", func(t *testing.T) {
		md := HostBranding{Name: "Orange", LogoURL: "https://x/logo.svg", UI: withoutTokens, Brand: "orange"}.Metadata()
		if md["branding_brand"] != "orange" {
			t.Errorf("brand: %v", md["branding_brand"])
		}
		if md["branding_logo_url"] != "https://x/logo.svg" {
			t.Errorf("logo url should win over an svg: %v", md["branding_logo_url"])
		}
		if _, ok := md["branding_css"]; ok {
			t.Errorf("no css expected, got %q", md["branding_css"])
		}
	})

	t.Run("an explicit block wins and nil UI is fine", func(t *testing.T) {
		md := HostBranding{Name: "X", CSS: ":root { --brand-hue: 1; }", UI: withTokens}.Metadata()
		if md["branding_css"] != ":root { --brand-hue: 1; }" {
			t.Errorf("css: %q", md["branding_css"])
		}
		md = HostBranding{Name: "X"}.Metadata()
		if len(md) != 1 {
			t.Errorf("only the name expected, got %v", md)
		}
	})

	t.Run("NewAdminServer applies it", func(t *testing.T) {
		keyPEM, certPEM := selfSignedCert(t)
		md := map[string]interface{}{
			"storeLocation":        t.TempDir() + "/admin.db",
			"tokenValidMinutes":    60,
			"accountServerURL":     "https://localhost:0",
			"operatorServiceURL":   "https://localhost:0",
			"defaultAdminEmail":    testAdminEmail,
			"defaultAdminPassword": testAdminPassword,
		}
		for k, v := range (HostBranding{Name: "Acme", UI: withTokens}).Metadata() {
			md[k] = v
		}
		srv, err := NewAdminServer(&server.ServerOptions{
			Application: "unit_testing", Component: "admin_server",
			PrivateKey: keyPEM, Certificate: certPEM, CA: certPEM,
			HTTPPort: 0, Messenger: false, Metadata: md,
		})
		if err != nil {
			t.Fatal(err)
		}
		if srv.branding.Name != "Acme" || srv.branding.CSS != tokens {
			t.Errorf("branding: %+v", srv.branding)
		}
	})
}

func TestHostFavicon(t *testing.T) {
	logo := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`)
	uiFS := fstest.MapFS{
		"index.html":  {Data: []byte(`<!doctype html><link rel="icon" href="/favicon.svg">`)},
		"favicon.svg": {Data: []byte("<svg>platform</svg>")},
	}
	get := func(t *testing.T, md map[string]interface{}) *httptest.ResponseRecorder {
		t.Helper()
		adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
		if url, ok := md["branding_logo_url"].(string); ok {
			adminServer.branding.LogoURL = url
		}
		adminServer.ServeUI(uiFS)
		adminServer.AddHandlers()
		rec := httptest.NewRecorder()
		adminServer.Router.ServeHTTP(rec, httptest.NewRequest("GET", "/favicon.svg", nil))
		return rec
	}

	t.Run("the host's svg is the favicon", func(t *testing.T) {
		rec := get(t, HostBranding{Name: "Acme", LogoSVG: logo}.Metadata())
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "image/svg+xml" {
			t.Errorf("content type %q", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("cache control %q", got)
		}
		if rec.Body.String() != string(logo) {
			t.Errorf("body %q", rec.Body.String())
		}
	})

	t.Run("a logo URL is a redirect", func(t *testing.T) {
		rec := get(t, HostBranding{Name: "Acme", LogoURL: "https://example.com/mark.svg", LogoSVG: logo}.Metadata())
		if rec.Code != http.StatusFound {
			t.Fatalf("status %d", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "https://example.com/mark.svg" {
			t.Errorf("location %q", got)
		}
	})

	t.Run("a percent-encoded data URI", func(t *testing.T) {
		rec := get(t, map[string]interface{}{"branding_logo_url": "data:image/svg+xml,%3Csvg%2F%3E"})
		if rec.Code != http.StatusOK || rec.Body.String() != "<svg/>" {
			t.Errorf("status %d body %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("without host branding the platform's favicon is served", func(t *testing.T) {
		rec := get(t, HostBranding{Name: "Acme"}.Metadata())
		if rec.Code != http.StatusOK || rec.Body.String() != "<svg>platform</svg>" {
			t.Errorf("status %d body %q", rec.Code, rec.Body.String())
		}
	})
}
