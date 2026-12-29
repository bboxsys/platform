package clientip

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// addressHeaders are the headers proxies write a client's address in.
var addressHeaders = []string{"x-forwarded-for", "x-real-ip", "forwarded", "true-client-ip", "cf-connecting-ip", "x-client-ip"}

// addressReads returns the places of f that read a client's address from a
// request by hand: a RemoteAddr that is not assigned to, and the name of an
// address header in a string. One "function: what" each.
func addressReads(f *ast.File) []string {
	var reads []string
	for _, decl := range f.Decls {
		where := "package"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			where = fn.Name.Name
		}
		set := map[ast.Expr]bool{}
		ast.Inspect(decl, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for _, l := range x.Lhs {
					set[l] = true
				}
			case *ast.SelectorExpr:
				if x.Sel.Name == "RemoteAddr" && !set[x] {
					reads = append(reads, where+": RemoteAddr")
				}
			case *ast.BasicLit:
				if x.Kind != token.STRING {
					return true
				}
				if s, err := strconv.Unquote(x.Value); err == nil && slices.Contains(addressHeaders, strings.ToLower(s)) {
					reads = append(reads, where+": "+strings.ToLower(s))
				}
			}
			return true
		})
	}
	return reads
}

// TestOneReaderOfTheClientAddress: no package of the module but this one
// takes a client's address from a request, so SetTrustedProxies decides for
// every log line, record and limit. The one other look at RemoteAddr asks
// whether the NATS bridge made the request.
func TestOneReaderOfTheClientAddress(t *testing.T) {
	allowed := []string{"admin/agent_identity.go: requestTransport: RemoteAddr"}
	var got []string
	files := 0
	root := ".."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); path != root && (n == "node_modules" || n == "vendor" || n == "clientip" || strings.HasPrefix(n, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		files++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, r := range addressReads(f) {
			got = append(got, filepath.ToSlash(rel)+": "+r)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("%d files read: not the module", files)
	}
	if !slices.Equal(got, allowed) {
		t.Errorf("reads of a client's address: %q, want %q; use FromRequest", got, allowed)
	}
}

// TestAddressReads: what the guard sees, and what it lets be.
func TestAddressReads(t *testing.T) {
	for body, want := range map[string][]string{
		`_ = r.RemoteAddr`:                      {"h: RemoteAddr"},
		`_ = c.RemoteAddr().String()`:           {"h: RemoteAddr"},
		`_ = r.Header.Get("X-Forwarded-For")`:   {"h: x-forwarded-for"},
		"_ = r.Header[`X-Real-Ip`]":             {"h: x-real-ip"},
		`r.RemoteAddr = "nats:ACCOUNT"`:         nil,
		`_ = r.Header.Get("X-Forwarded-Proto")`: nil,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "probe.go", "package p\nfunc h() { "+body+" }\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := addressReads(f); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}
