package installation

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheStepUpIsAskedWithThePersonsOwnBearer(t *testing.T) {
	until := time.Date(2026, 3, 1, 12, 15, 0, 0, time.UTC)
	var got []*http.Request
	var codes []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r)
		var in struct{ Code string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		codes = append(codes, in.Code)
		_ = json.NewEncoder(w).Encode(client.StepUpState{Required: true, Enrolled: true, Until: until})
	}))
	defer srv.Close()
	s := NewStepUp(StepUpClientOptions{AdminURL: srv.URL, Client: srv.Client()})
	want := client.StepUpState{Required: true, Enrolled: true, Until: until}
	for range 2 {
		state, err := s.State(t.Context(), "ACCT", "persons-token")
		require.NoError(t, err)
		assert.Equal(t, want, state)
	}
	state, err := s.Open(t.Context(), "ACCT", "persons-token", "123456")
	require.NoError(t, err)
	assert.Equal(t, want, state)
	require.Len(t, got, 3, "no answer is cached")
	assert.Equal(t, []string{"", "", "123456"}, codes)
	for _, r := range got {
		assert.Equal(t, "Bearer persons-token", r.Header.Get("Authorization"))
		assert.Equal(t, "ACCT", r.Header.Get("X-Blackbox-AccountID"))
		assert.Equal(t, stepUpPath, r.URL.RequestURI())
	}
	_, err = s.State(t.Context(), "ACCT", "")
	assert.ErrorIs(t, err, ErrUnavailable, "nobody's step-up is asked with no bearer")
	assert.Len(t, got, 3)
}

func TestAStepUpThatCannotBeReadIsNotOpen(t *testing.T) {
	status, body := 0, ""
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	s := NewStepUp(StepUpClientOptions{AdminURL: srv.URL, Client: srv.Client()})
	for _, c := range []struct {
		status       int
		body, reason string // reason of a refusal to POST; "" is no answer
	}{
		{403, `{"error":"x","reason":"invalid"}`, client.StepUpInvalid},
		{403, `{"error":"x","reason":"not_enrolled"}`, client.StepUpNotEnrolled},
		{429, `{"error":"x","reason":"rate_limited"}`, client.StepUpRateLimited},
		{400, `{"error":"a code is required"}`, client.StepUpInvalid},
		{403, `{"error":"a user is required"}`, ""},
		{403, `{"error":"x","reason":"something else"}`, ""},
		{429, `{}`, ""},
		{401, `{}`, ""},
		{404, `{}`, ""},
		{302, `{"required":false}`, ""},
		{500, `{"required":false}`, ""},
		{503, ``, ""},
		{200, `{}`, ""},
		{200, `null`, ""},
		{200, `not json`, ""},
	} {
		status, body = c.status, c.body
		name := fmt.Sprint(c.status, " ", c.body)
		state, err := s.State(t.Context(), "ACCT", "persons-token")
		assert.ErrorIs(t, err, ErrUnavailable, name)
		assert.Zero(t, state, name)
		state, err = s.Open(t.Context(), "ACCT", "persons-token", "123456")
		assert.Zero(t, state, name)
		if c.reason == "" {
			assert.ErrorIs(t, err, ErrUnavailable, name)
		} else {
			refusal := (*client.StepUpRefusal)(nil)
			require.True(t, errors.As(err, &refusal), name)
			assert.Equal(t, c.reason, refusal.Reason, name)
			assert.NotErrorIs(t, err, ErrUnavailable, name)
		}
		for _, no := range []string{"123456", "persons-token", "127.0.0.1"} {
			assert.NotContains(t, err.Error(), no, name)
		}
	}
	srv.Close()
	_, err := s.Open(t.Context(), "ACCT", "persons-token", "123456")
	assert.ErrorIs(t, err, ErrUnavailable)
}
