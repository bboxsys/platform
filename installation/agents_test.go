package installation

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/admin/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// answering is a service that gives one answer to everything.
func answering(t *testing.T, h http.HandlerFunc) ClientOptions {
	t.Helper()
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	return ClientOptions{BaseURL: s.URL, Client: s.Client(), Account: "AHOME", Token: func() (string, error) { return "own-bearer", nil }}
}

func says(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = io.WriteString(w, body) }
}

// Who asks for the list deletes what is not in it, so nothing but a whole
// list may look like one.
func TestNoAnswerButAWholeListIsAList(t *testing.T) {
	const one = `{"account_id":"A","name":"reader","managed_by":"test","kind":"host","public_key":"U"}`
	for name, h := range map[string]http.HandlerFunc{
		"null":                says(200, `null`),
		"nothing":             says(200, ``),
		"an object":           says(200, `{"items":[`+one+`],"has_more":true}`),
		"a list cut short":    says(200, `[`+one+`,`),
		"a page of something": says(200, `<html></html>`),
		"an entry of nobody":  says(200, `[`+one+`,{}]`),
		"another status":      says(206, `[`+one+`]`),
		"a route not there":   says(404, `404 page not found`),
		"a bad request":       says(400, `{"error":"no"}`),
		"a refusal":           says(403, `{"error":"forbidden"}`),
		"a failure":           says(500, `[]`),
		"an answer broken off": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "99")
			_, _ = io.WriteString(w, "[]")
		},
	} {
		states, err := NewAgents(answering(t, h)).ManagedAgentStates()
		assert.ErrorIs(t, err, ErrUnavailable, name)
		assert.Nil(t, states, name)
	}
	states, err := NewAgents(answering(t, says(200, `[]`))).ManagedAgentStates()
	require.NoError(t, err)
	assert.Empty(t, states)
	assert.NotNil(t, states)
}

func TestAnAccountIsMissingOnlyWhenTheAdminServerSaysSo(t *testing.T) {
	for name, c := range map[string]struct {
		h    http.HandlerFunc
		want bool
	}{
		"there":              {says(200, `{"account":{"id":"A","name":"a"},"identities":[]}`), true},
		"not there":          {says(200, `{"account":null,"identities":[]}`), false},
		"an empty answer":    {says(200, `{}`), true},
		"no answer":          {says(502, ``), true},
		"a refusal":          {says(403, ``), true},
		"a bad request":      {says(400, `{"account":null,"identities":[]}`), true},
		"something else":     {says(200, `[]`), true},
		"half of the answer": {says(200, `{"account":null}`), true},
	} {
		assert.Equal(t, c.want, NewAgents(answering(t, c.h)).AccountExists("A"), name)
	}
}

func TestAnAnswerAboutAnotherAgentIsNone(t *testing.T) {
	a := NewAgents(answering(t, says(200, `{"account_id":"A","name":"writer","public_key":"U","deleted":true}`)))
	_, err := a.ApplyManagedAgent(client.ManagedAgent{AccountID: "A", Name: "reader"})
	assert.ErrorIs(t, err, ErrUnavailable)
	assert.ErrorIs(t, a.DeleteManagedAgent("A", "reader"), ErrUnavailable)
	assert.ErrorIs(t, NewAgents(answering(t, says(200, `{"name":"reader"}`))).DeleteManagedAgent("A", "reader"), ErrUnavailable)
	assert.ErrorIs(t, NewAgents(answering(t, says(404, `404 page not found`))).DeleteManagedAgent("A", "reader"), ErrUnavailable, "a route that is not there deleted nothing")
	assert.Error(t, a.DeleteManagedAgent("A", ".."), "no other path")
}

// An admin server from before removals were kept has no such route, which is
// not the word that nothing was removed; and what is no list is no answer.
func TestTheRemovalsAreWholeOrAnError(t *testing.T) {
	const one = `{"account_id":"A","name":"reader","generation":3,"removed_at":"2026-01-02T03:04:05Z"}`
	list, err := NewAgents(answering(t, says(200, `[`+one+`]`))).ManagedAgentRemovals()
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, int64(3), list[0].Generation)
	list, err = NewAgents(answering(t, says(404, `404 page not found`))).ManagedAgentRemovals()
	assert.ErrorIs(t, err, ErrRemovalsNotKept)
	assert.NotErrorIs(t, err, ErrUnavailable)
	assert.Nil(t, list)
	for name, h := range map[string]http.HandlerFunc{
		"null":                says(200, `null`),
		"an object":           says(200, `{}`),
		"a list cut short":    says(200, `[`+one+`,`),
		"an entry of nobody":  says(200, `[`+one+`,{}]`),
		"a refusal":           says(403, `{"error":"forbidden"}`),
		"a failure":           says(500, `[]`),
		"a page of something": says(200, `<html></html>`),
	} {
		list, err := NewAgents(answering(t, h)).ManagedAgentRemovals()
		assert.ErrorIs(t, err, ErrUnavailable, name)
		assert.Nil(t, list, name)
	}
}
