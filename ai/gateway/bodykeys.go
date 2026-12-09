package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
)

// topLevelKeys returns the keys of a JSON object's top level, decoded and
// in order, repeats included. raw must already have parsed as a JSON
// object; ok is false when it does not scan as one. It reads the bytes
// once and copies nothing but the keys.
func topLevelKeys(raw []byte) (keys []string, ok bool) {
	depth := 0
	expectKey := false
	for i := 0; i < len(raw); i++ {
		switch ch := raw[i]; ch {
		case '"':
			end, escaped := i+1, false
			for end < len(raw) && raw[end] != '"' {
				if raw[end] == '\\' {
					escaped = true
					end++
				}
				end++
			}
			if end >= len(raw) {
				return nil, false
			}
			if depth == 1 && expectKey {
				key := string(raw[i+1 : end])
				if escaped {
					if json.Unmarshal(raw[i:end+1], &key) != nil {
						return nil, false
					}
				}
				keys = append(keys, key)
				expectKey = false
			}
			i = end
		case '{', '[':
			depth++
			if depth == 1 {
				if ch != '{' {
					return nil, false
				}
				expectKey = true
			}
		case '}', ']':
			depth--
		case ',':
			if depth == 1 {
				expectKey = true
			}
		}
	}
	return keys, depth == 0
}

// namesModelTwice reports whether a body's top level names its model more
// than once: model twice, or another key that folds to model (Model,
// MODEL). Decoders disagree on which of such keys wins, so the gateway
// and the upstream could read different models.
func namesModelTwice(keys []string) bool {
	n := 0
	for _, k := range keys {
		switch {
		case k == "model":
			n++
		case strings.EqualFold(k, "model"):
			return true
		}
	}
	return n > 1
}

// routingKey returns the first top-level key that would choose another
// model or route on an upstream that sends the provider policy
// (OpenRouter's models and route), or "".
func routingKey(keys []string) string {
	for _, k := range keys {
		if strings.EqualFold(k, "models") || strings.EqualFold(k, "route") {
			return k
		}
	}
	return ""
}

// checkModelKeys answers 400 for a chat or messages body that names its
// model more than once. It runs after the body is read and before the
// alias is picked.
func (s *Server) checkModelKeys(w http.ResponseWriter, c *call, raw []byte) ([]string, bool) {
	keys, ok := topLevelKeys(raw)
	if !ok || namesModelTwice(keys) {
		c.status, c.outcome = http.StatusBadRequest, "bad_request"
		s.writeCallError(w, c, c.status, errInvalid, "the request body names its model more than once")
		return nil, false
	}
	return keys, true
}

// sendsPolicy reports whether the alias or its fallback is on an upstream
// that sends the provider policy.
func (s *Server) sendsPolicy(a Alias) bool {
	for _, t := range s.triesOf("", a) {
		if up := s.upstreams[t.alias.Upstream]; up != nil && up.cfg.SendsProviderPolicy() {
			return true
		}
	}
	return false
}
