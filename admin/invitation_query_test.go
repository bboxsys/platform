package admin

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// invitationKey says whether a query or form key names an invitation.
func invitationKey(key string) bool {
	k := strings.ToLower(key)
	return strings.Contains(k, "invite") || strings.Contains(k, "invitation")
}

// invitationURLReads returns the reads of an invitation key from a
// request's query string or form in files (one package), one
// "file: function: spelling" per read. A key is a string literal, a
// constant of the package, or a sum of those. A read is any of
//
//	X.Query().Get(k), X.Query().Has(k), X.Query()[k]
//	X.FormValue(k), X.PostFormValue(k)
//	X.Form.Get(k), X.Form[k], X.PostForm.Get(k), X.PostForm[k]
//	v.Get(k), v.Has(k), v[k] for a v held from any of X.Query(),
//	X.Form, X.PostForm or url.ParseQuery(...)
//
// A header's Get and mux.Vars are not reads of the URL's query.
func invitationURLReads(t *testing.T, files map[string]*ast.File) []string {
	t.Helper()
	consts := map[string]string{}
	var keyOf func(e ast.Expr) (string, bool)
	keyOf = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		case *ast.Ident:
			s, ok := consts[x.Name]
			return s, ok
		case *ast.ParenExpr:
			return keyOf(x.X)
		case *ast.BinaryExpr:
			if x.Op != token.ADD {
				return "", false
			}
			a, ok := keyOf(x.X)
			if !ok {
				return "", false
			}
			b, ok := keyOf(x.Y)
			return a + b, ok
		}
		return "", false
	}
	// Constants first, in as many passes as it takes for one defined
	// from another.
	for range 4 {
		for _, f := range files {
			ast.Inspect(f, func(n ast.Node) bool {
				gd, ok := n.(*ast.GenDecl)
				if !ok || gd.Tok != token.CONST {
					return true
				}
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							if s, ok := keyOf(vs.Values[i]); ok {
								consts[name.Name] = s
							}
						}
					}
				}
				return true
			})
		}
	}

	var reads []string
	for name, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			held := map[string]bool{}
			var isValues func(e ast.Expr) bool
			isValues = func(e ast.Expr) bool {
				switch x := e.(type) {
				case *ast.ParenExpr:
					return isValues(x.X)
				case *ast.CallExpr:
					sel, ok := x.Fun.(*ast.SelectorExpr)
					return ok && sel.Sel.Name == "Query" && len(x.Args) == 0
				case *ast.SelectorExpr:
					return x.Sel.Name == "Form" || x.Sel.Name == "PostForm"
				case *ast.Ident:
					return held[x.Name]
				}
				return false
			}
			holds := func(e ast.Expr) bool {
				if isValues(e) {
					return true
				}
				call, ok := e.(*ast.CallExpr)
				if !ok {
					return false
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				return ok && sel.Sel.Name == "ParseQuery"
			}
			hold := func(lhs []ast.Expr, rhs []ast.Expr) {
				if len(rhs) != 1 || len(lhs) == 0 || !holds(rhs[0]) {
					return
				}
				if id, ok := lhs[0].(*ast.Ident); ok && id.Name != "_" {
					held[id.Name] = true
				}
			}
			report := func(spelling string, key ast.Expr) {
				k, ok := keyOf(key)
				if ok && invitationKey(k) {
					reads = append(reads, filepath.Base(name)+": "+fn.Name.Name+": "+spelling+"("+strconv.Quote(k)+")")
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt:
					hold(x.Lhs, x.Rhs)
				case *ast.ValueSpec:
					lhs := make([]ast.Expr, len(x.Names))
					for i, id := range x.Names {
						lhs[i] = id
					}
					hold(lhs, x.Values)
				case *ast.CallExpr:
					sel, ok := x.Fun.(*ast.SelectorExpr)
					if !ok || len(x.Args) != 1 {
						return true
					}
					switch sel.Sel.Name {
					case "FormValue", "PostFormValue":
						report(sel.Sel.Name, x.Args[0])
					case "Get", "Has":
						if isValues(sel.X) {
							report(sel.Sel.Name, x.Args[0])
						}
					}
				case *ast.IndexExpr:
					if isValues(x.X) {
						report("index", x.Index)
					}
				}
				return true
			})
		}
	}
	return reads
}

// parsePackage parses the non-test Go files of dir.
func parsePackage(t *testing.T, dir string) map[string]*ast.File {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		files[name] = f
	}
	return files
}

// TestTheInvitationReadGuardSeesEverySpelling: the guard of
// TestNoRouteTakesAnInvitationTokenInTheURL catches a read of an
// invitation from the query string or the form however it is spelled,
// and nothing else.
func TestTheInvitationReadGuardSeesEverySpelling(t *testing.T) {
	const head = "package admin\nimport (\"net/http\"; \"net/url\"; \"github.com/gorilla/mux\")\nvar _ = url.ParseQuery\nvar _ = mux.Vars\n"
	parse := func(body string) map[string]*ast.File {
		f, err := parser.ParseFile(token.NewFileSet(), "probe.go", head+body, 0)
		require.NoError(t, err)
		return map[string]*ast.File{"probe.go": f}
	}
	for name, body := range map[string]string{
		"direct Get":         `func h(w http.ResponseWriter, r *http.Request) { _ = r.URL.Query().Get("invite_token") }`,
		"Has":                `func h(w http.ResponseWriter, r *http.Request) { _ = r.URL.Query().Has("invitation") }`,
		"Query held first":   `func h(w http.ResponseWriter, r *http.Request) { q := r.URL.Query(); _ = q.Get("invite_token") }`,
		"Query held by var":  `func h(w http.ResponseWriter, r *http.Request) { var q = r.URL.Query(); _ = q["invite_token"] }`,
		"Query indexed":      `func h(w http.ResponseWriter, r *http.Request) { _ = r.URL.Query()["invite_token"] }`,
		"FormValue":          `func h(w http.ResponseWriter, r *http.Request) { _ = r.FormValue("invite_token") }`,
		"PostFormValue":      `func h(w http.ResponseWriter, r *http.Request) { _ = r.PostFormValue("invite_token") }`,
		"Form indexed":       `func h(w http.ResponseWriter, r *http.Request) { _ = r.Form["invite_token"] }`,
		"PostForm Get":       `func h(w http.ResponseWriter, r *http.Request) { _ = r.PostForm.Get("invite_token") }`,
		"ParseQuery":         `func h(w http.ResponseWriter, r *http.Request) { v, _ := url.ParseQuery(r.URL.RawQuery); _ = v.Get("invite_token") }`,
		"key in a constant":  `const inviteParam = "invite_token"; func h(w http.ResponseWriter, r *http.Request) { _ = r.URL.Query().Get(inviteParam) }`,
		"constant of consts": `const p = "invite"; const k = p + "_token"; func h(w http.ResponseWriter, r *http.Request) { _ = r.URL.Query().Get(k) }`,
		"key in a sum":       "func h(w http.ResponseWriter, r *http.Request) { _ = r.URL.Query().Get(\"invite\" + `_token`) }",
		"in a closure":       `func h() http.HandlerFunc { return func(w http.ResponseWriter, r *http.Request) { q := r.URL.Query(); _ = q.Get("invite_token") } }`,
	} {
		assert.Len(t, invitationURLReads(t, parse(body)), 1, "the guard misses a read spelled as %s", name)
	}
	for name, body := range map[string]string{
		"a header":       `func h(w http.ResponseWriter, r *http.Request) { _ = r.Header.Get("invite_token") }`,
		"a mux variable": `func h(w http.ResponseWriter, r *http.Request) { _ = mux.Vars(r)["invitation"] }`,
		"another key":    `func h(w http.ResponseWriter, r *http.Request) { q := r.URL.Query(); _ = q.Get("return_to") }`,
		"a map":          `func h(m map[string]string) { _ = m["invitation"] }`,
	} {
		assert.Empty(t, invitationURLReads(t, parse(body)), "the guard flags %s", name)
	}
}

// TestTheRetiredFormsTouchNothing: a retired GET with a live invitation
// and an enabled connection answers 410 with no Location, no Set-Cookie
// and a JSON body, whatever its path or query.
func TestTheRetiredFormsTouchNothing(t *testing.T) {
	f := newVaultFixture(t)
	const issuer = "https://idp.example.com"
	fakeIdP(f.as, issuer)
	fakeIdP(f.as, user.GoogleIssuerURL)
	conn := user.NewOIDCConnection(f.tenant, "acme", issuer, "client-id", "client-secret", "https://console.example.com/api/v1/oidc/acme/callback")
	require.NoError(t, f.as.Store().PutOIDCConnection(f.tenant, conn))
	f.as.oauthConfig = &OAuthConfig{Enabled: true, GoogleClientID: "google-client", GoogleClientSecret: "google-secret", RedirectURI: "https://console.example.com/oauth/callback"}

	for _, p := range []string{
		"/api/v1/oidc/acme/authorize?invite_token=made-up&return_to=/x",
		"/api/v1/oidc/acme/authorize?invite_token=made-up&invite_token=other",
		"/api/v1/oidc/ACME/authorize",
		"/api/v1/oidc/acme%2Fx/authorize",
		"/api/v1/oauth/google/authorize?invite_token=made-up",
	} {
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, p, nil))
		if rr.Code == http.StatusNotFound || rr.Code == http.StatusMovedPermanently {
			continue // not this route
		}
		assert.Equal(t, http.StatusGone, rr.Code, p)
		assert.Empty(t, rr.Header().Get("Location"), p)
		assert.Empty(t, rr.Header().Get("Set-Cookie"), p)
		assert.Equal(t, "application/json", rr.Header().Get("Content-Type"), p)
	}
}
