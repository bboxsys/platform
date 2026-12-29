package admin

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// routeAnswersFile is what each kind of caller is answered at each route of
// the admin, by a host that names no service process. Write it anew with
// UPDATE_ROUTE_ANSWERS=1 and read its diff: a line that changes is somebody
// who gains or loses a route.
const routeAnswersFile = "testdata/route_answers.txt"

// answerCallers are the callers of the table: none is of a service process,
// so nothing of theirs may rest on whether the host names one.
var answerCallers = []string{
	"nobody", "super administrator", "super administrator's API key", "administrator", "administrator's API key",
	"member", "viewer", "agent", "managed agent", "service", "service's API key",
}

// aboutProcesses are the answers that say what the host named, or that it
// named nothing yet (TestTheTableOfEveryServiceRouteAndCaller has them).
var aboutProcesses = regexp.MustCompile(`^(POST /api/v1/services/(pair|renew|signin)|GET /api/v1/services/processes: 200|GET /api/v1/services: 200 \[\{)`)

var publicKeyWord = regexp.MustCompile(`^[A-Z2-7]{56}$`)

// answerShape is a body without its values: the names of an object's fields,
// a list as its first element, and "text" for what is no JSON.
func answerShape(body []byte) string {
	if len(strings.TrimSpace(string(body))) == 0 {
		return "nothing"
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return "text"
	}
	switch v := v.(type) {
	case map[string]any:
		names := make([]string, 0, len(v))
		for name := range v {
			names = append(names, publicKeyWord.ReplaceAllString(name, "KEY"))
		}
		sort.Strings(names)
		return "{" + strings.Join(slices.Compact(names), " ") + "}"
	case []any:
		if len(v) == 0 {
			return "[]"
		}
		first, _ := json.Marshal(v[0])
		return "[" + answerShape(first) + "]"
	}
	return "value"
}

// routeAnswers asks every route as every caller, with an empty object, and
// answers a line for each answer a route gives, with who gets it.
func (f *vaultFixture) routeAnswers(t *testing.T, bearers map[string]tableCaller) []string {
	t.Helper()
	routes := walkAdminRoutes(t, f.as)
	// Last what ends the sessions the walk goes on with.
	const ends = "/api/v1/users/me/revoke-sessions"
	slices.SortStableFunc(routes, func(a, b [2]string) int {
		return strings.Compare(fmt.Sprint(a[1] == ends), fmt.Sprint(b[1] == ends))
	})
	var lines []string
	for _, rt := range routes {
		var answers []string
		who := map[string][]string{}
		for _, name := range answerCallers {
			c, ok := bearers[name]
			require.True(t, ok, name)
			rr := f.send(t, c.bearer, c.account, rt[0], pathVar.ReplaceAllString(rt[1], "walkvalue"), map[string]any{})
			shape := answerShape(rr.Body.Bytes())
			if location := rr.Header().Get("Location"); location != "" {
				shape = "a redirect"
			}
			answer := fmt.Sprintf("%d %s", rr.Code, shape)
			if who[answer] == nil {
				answers = append(answers, answer)
			}
			who[answer] = append(who[answer], name)
		}
		sort.Strings(answers)
		for _, answer := range answers {
			lines = append(lines, fmt.Sprintf("%s %s: %s: %s", rt[0], rt[1], answer, strings.Join(who[answer], ", ")))
		}
	}
	return lines
}

// TestWhatEachCallerIsAnsweredAtEachRoute: a host that names no service
// process answers everybody as routeAnswersFile has it, and one that names
// some answers those who are in none of them the same.
func TestWhatEachCallerIsAnsweredAtEachRoute(t *testing.T) {
	alone := newVaultFixture(t)
	bearers, _ := alone.everyCaller(t, false)
	got := alone.routeAnswers(t, bearers)
	require.Greater(t, len(got), 300)
	if os.Getenv("UPDATE_ROUTE_ANSWERS") != "" {
		require.NoError(t, os.WriteFile(routeAnswersFile, []byte(strings.Join(got, "\n")+"\n"), 0o644))
	}
	raw, err := os.ReadFile(routeAnswersFile)
	require.NoError(t, err)
	want := strings.Split(strings.TrimSpace(string(raw)), "\n")
	assert.Equal(t, want, got, "who is answered what has changed: UPDATE_ROUTE_ANSWERS=1 writes the file, for a change that is meant")

	named := newVaultFixture(t)
	bearers, _ = named.everyCaller(t, true)
	others := func(lines []string) []string {
		return slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return aboutProcesses.MatchString(l) })
	}
	assert.Equal(t, others(got), others(named.routeAnswers(t, bearers)), "a host that names service processes answers another who is in none")
}
