package logger

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

const (
	testKey     = "bbk_AbCdEfGhIjKlMnOpQrStUvWxYz0123456789-_AbCdE"
	testGateway = "bgw_AbCdEfGhIjKlMnOpQrStUvWxYz0123456789-_AbCdE"
)

// Whatever field or message a platform key is put in, no writer below the
// logger sees it: the capture a NATS publisher and the log store read holds
// the prefix alone.
func TestNoLogLineCarriesAPlatformKey(t *testing.T) {
	pub := &fakePublisher{connected: true}
	l := NewLogger("test", "redact")
	l.AttachPublisher(pub, "redact", 100)
	l.InfoE().Str("userID", testKey).Strs("aliases", []string{"a", testGateway}).Any("header", map[string]string{"X-Request-Id": testKey}).Msg("named " + testKey)
	l.ErrorE().Err(assert.AnError).Str("account", "acct-"+testGateway).Msg("refused")
	entries := pub.waitForEntries(2)
	if assert.Len(t, entries, 2) {
		raw, err := json.Marshal(entries)
		assert.NoError(t, err)
		all := string(raw)
		assert.NotContains(t, all, testKey[8:])
		assert.NotContains(t, all, testGateway[8:])
		assert.Contains(t, all, "bbk_...")
		assert.Contains(t, all, "bgw_...")
	}
	// A line without a key is passed as it is.
	p := []byte(`{"message":"bbk and bgw are prefixes"}`)
	assert.Equal(t, string(p), string(redactKeyBytes(p)))
}

// A key whose prefix is percent-encoded is cut from the path too, and one
// sent as a request id is not kept.
func TestAKeyInAnOddPlaceIsNotLogged(t *testing.T) {
	for _, path := range []string{
		"/api/v1/apikeys/" + testKey,
		"/api/v1/apikeys/%62bk_" + testKey[4:],
		"/api/v1/apikeys/b%62k_" + testKey[4:],
		"/api/v1/gateway/keys/%62%67%77_" + testGateway[4:],
	} {
		got := LoggablePath(path)
		assert.NotContains(t, got, testKey[8:], path)
		assert.Contains(t, got, "_...", path)
	}
	assert.Equal(t, "/api/v1/users/a%20b", LoggablePath("/api/v1/users/a%20b"), "an ordinary escape stays as it is")
	assert.False(t, validRequestID(testKey))
	assert.True(t, validRequestID("req-123"))

	_, e := accessLine(t, func() *http.Request {
		r := httptest.NewRequest(http.MethodDelete, "/api/v1/apikeys/%62bk_"+testKey[4:], nil)
		r.Header.Set("X-Request-Id", testKey)
		return r
	}(), func(w http.ResponseWriter, r *http.Request) {})
	for k, v := range e.Fields {
		if s, ok := v.(string); ok {
			assert.NotContains(t, s, testKey[8:], k)
		}
	}
}
