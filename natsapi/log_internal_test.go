package natsapi

import "testing"

func TestLoggedPathHasNoQuery(t *testing.T) {
	for in, want := range map[string]string{
		"/api/v1/knowledge/search?q=secret": "/api/v1/knowledge/search",
		"/api/v1/users":                     "/api/v1/users",
		"":                                  "",
	} {
		if got := pathOnly(in); got != want {
			t.Errorf("pathOnly(%q) = %q, want %q", in, got, want)
		}
	}
}
