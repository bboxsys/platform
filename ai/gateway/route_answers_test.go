package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// routeAnswersFile is what each kind of caller is answered at each route of
// the gateway where no service holds a capability. Write it anew with
// UPDATE_ROUTE_ANSWERS=1 and read its diff: a line that changes is somebody
// who gains or loses a route.
const routeAnswersFile = "testdata/route_answers.txt"

var routeVariable = regexp.MustCompile(`\{[^}]+\}`)

// answerShape is a body without its values: the names of an object's fields,
// a list as its first element, and "text" for what is no JSON.
func answerShape(body string) string {
	var v any
	if json.Unmarshal([]byte(body), &v) != nil {
		return "text"
	}
	switch v := v.(type) {
	case map[string]any:
		names := make([]string, 0, len(v))
		for name := range v {
			names = append(names, name)
		}
		sort.Strings(names)
		return "{" + strings.Join(names, " ") + "}"
	case []any:
		if len(v) == 0 {
			return "[]"
		}
		first, _ := json.Marshal(v[0])
		return "[" + answerShape(string(first)) + "]"
	}
	return "value"
}

// routeAnswers asks every route as every caller, with an empty object, and
// answers a line for each answer a route gives, with who gets it.
func (f *fixture) routeAnswers(t *testing.T) []string {
	t.Helper()
	callers := []struct {
		name string
		id   identity
	}{
		{"nobody", identity{}},
		{"an administrator", f.admin},
		{"a user", f.user},
		{"a user without a grant", f.nobody},
		{"an agent", f.agent},
		{"another account's administrator", f.tenant},
		{"an account not trusted", f.stranger},
		{"a gateway key", asKey(f.createKey(t, f.user, "walk", 0).Key)},
	}
	var routes [][2]string
	require.NoError(t, f.gw.Router.Walk(func(r *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		path, err := r.GetPathTemplate()
		methods, merr := r.GetMethods()
		if err != nil || merr != nil {
			return nil
		}
		for _, m := range methods {
			routes = append(routes, [2]string{m, path})
		}
		return nil
	}))
	sort.Slice(routes, func(i, j int) bool { return routes[i][1]+routes[i][0] < routes[j][1]+routes[j][0] })
	var lines []string
	for _, rt := range routes {
		var answers []string
		who := map[string][]string{}
		for _, c := range callers {
			r := f.do(t, c.id, rt[0], routeVariable.ReplaceAllString(rt[1], "walkvalue"), map[string]any{}, c.id.account != "")
			answer := fmt.Sprintf("%d %s", r.status, answerShape(r.body))
			if who[answer] == nil {
				answers = append(answers, answer)
			}
			who[answer] = append(who[answer], c.name)
		}
		sort.Strings(answers)
		for _, answer := range answers {
			lines = append(lines, fmt.Sprintf("%s %s: %s: %s", rt[0], rt[1], answer, strings.Join(who[answer], ", ")))
		}
	}
	return lines
}

// TestWhatEachCallerIsAnsweredAtEachRouteOfTheGateway: with identities that
// know no capability, everybody is answered as routeAnswersFile has it, and
// where a service holds one, everybody else is answered the same.
func TestWhatEachCallerIsAnsweredAtEachRouteOfTheGateway(t *testing.T) {
	got := newFixture(t).routeAnswers(t)
	require.Greater(t, len(got), 80)
	if os.Getenv("UPDATE_ROUTE_ANSWERS") != "" {
		require.NoError(t, os.WriteFile(routeAnswersFile, []byte(strings.Join(got, "\n")+"\n"), 0o644))
	}
	raw, err := os.ReadFile(routeAnswersFile)
	require.NoError(t, err)
	want := strings.Split(strings.TrimSpace(string(raw)), "\n")
	assert.Equal(t, want, got, "who is answered what has changed: UPDATE_ROUTE_ANSWERS=1 writes the file, for a change that is meant")

	held, ids := newHoldersFixture(t)
	holder := mint(t, held.ids, held.home, "holder@example.com", true)
	ids.held[holder.key] = []string{admin.CapabilityAgentsManage, admin.CapabilityGatewayRead}
	assert.Equal(t, got, held.routeAnswers(t))
}
