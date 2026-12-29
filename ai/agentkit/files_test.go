package agentkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bboxsys/platform/ai"
)

func call(t *testing.T, tools []ai.Tool, name string, input any) ai.Result {
	t.Helper()
	raw, _ := json.Marshal(input)
	for _, tool := range tools {
		if tool.Name() == name {
			res, err := tool.Execute(context.Background(), raw)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return res
		}
	}
	t.Fatalf("no tool %s", name)
	return ai.Result{}
}

func sample(t *testing.T) *Files {
	f := NewFiles(0, 0)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.Add("alert.json", []byte("{\n \"alertname\": \"KubePodCrashLooping\",\n \"pod\": \"api-1\"\n}\n")))
	must(f.Add("logs/api-1.log", []byte("start\nERROR connection refused\nretry\nerror again\n")))
	var long strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&long, "line %d\n", i)
	}
	must(f.Add("long.txt", []byte(long.String())))
	return f
}

func TestTheFileToolsAreThreeAndReadOnly(t *testing.T) {
	var names []string
	for _, tool := range sample(t).Tools() {
		names = append(names, tool.Name())
		if !tool.ReadOnly() {
			t.Errorf("%s is not read-only", tool.Name())
		}
		if !json.Valid(tool.InputSchema()) {
			t.Errorf("%s schema is not JSON", tool.Name())
		}
	}
	if strings.Join(names, ",") != "list_files,read_file,grep" {
		t.Errorf("tools = %v", names)
	}
}

func TestListFiles(t *testing.T) {
	got := call(t, sample(t).Tools(), "list_files", map[string]any{}).Content
	want := "alert.json\t57 bytes\t4 lines\nlogs/api-1.log\t49 bytes\t4 lines\nlong.txt\t"
	if !strings.HasPrefix(got, want) {
		t.Errorf("list = %q", got)
	}
	if got := call(t, NewFiles(0, 0).Tools(), "list_files", map[string]any{}).Content; got != "(no files)" {
		t.Errorf("empty = %q", got)
	}
}

func TestReadFileNumbersLinesAndPages(t *testing.T) {
	tools := sample(t).Tools()
	got := call(t, tools, "read_file", map[string]any{"path": "logs/api-1.log"}).Content
	if got != "     1\tstart\n     2\tERROR connection refused\n     3\tretry\n     4\terror again\n" {
		t.Errorf("whole = %q", got)
	}
	got = call(t, tools, "read_file", map[string]any{"path": "logs/api-1.log", "offset": 2, "limit": 2}).Content
	if got != "     2\tERROR connection refused\n     3\tretry\n[lines 2-3 of 4; read on with offset 4]\n" {
		t.Errorf("part = %q", got)
	}
	got = call(t, tools, "read_file", map[string]any{"path": "long.txt"}).Content
	if !strings.Contains(got, "  2000\tline 2000\n[lines 1-2000 of 3000; read on with offset 2001]") || strings.Contains(got, "line 2001") {
		t.Errorf("default limit: %q", got[len(got)-120:])
	}
	if res := call(t, tools, "read_file", map[string]any{"path": "alert.json", "offset": 99}); !res.IsError {
		t.Errorf("past the end = %+v", res)
	}
}

// TestTheFileToolsFindNothingOutsideTheSet: no name reaches the file
// system, so a credential's path, a parent directory or an absolute path
// finds nothing, and the answer does not echo it.
func TestTheFileToolsFindNothingOutsideTheSet(t *testing.T) {
	tools := sample(t).Tools()
	for _, name := range []string{
		"/run/agent/bearer", "/var/run/secrets/kubernetes.io/serviceaccount/token", "/etc/passwd",
		"../alert.json", "logs/../alert.json", "./alert.json", "/alert.json", "", "logs", "logs/",
		"ALERT.JSON", "alert.json\x00", "/proc/self/environ",
	} {
		res := call(t, tools, "read_file", map[string]any{"path": name})
		if !res.IsError || !strings.Contains(res.Content, "no such file") {
			t.Errorf("read_file(%q) = %+v", name, res)
		}
		if name != "" && strings.Contains(res.Content, name) {
			t.Errorf("read_file(%q) echoes the name", name)
		}
	}
	for _, glob := range []string{"/run/agent/*", "/etc/*", "../*", "/**", "/*/*"} {
		res := call(t, tools, "grep", map[string]any{"pattern": ".", "glob": glob})
		if res.Content != "(no matches)" {
			t.Errorf("grep glob %q = %q", glob, res.Content)
		}
	}
}

func TestGrep(t *testing.T) {
	tools := sample(t).Tools()
	got := call(t, tools, "grep", map[string]any{"pattern": "error", "ignore_case": true}).Content
	if got != "logs/api-1.log:2: ERROR connection refused\nlogs/api-1.log:4: error again\n" {
		t.Errorf("ignore case = %q", got)
	}
	got = call(t, tools, "grep", map[string]any{"pattern": "pod|line 1$", "glob": "*.json"}).Content
	if got != "alert.json:3:  \"pod\": \"api-1\"\n" {
		t.Errorf("glob = %q", got)
	}
	got = call(t, tools, "grep", map[string]any{"pattern": "^line", "max_matches": 3}).Content
	if strings.Count(got, "long.txt:") != 3 || !strings.Contains(got, "[stopped at 3 matches") {
		t.Errorf("cap = %q", got)
	}
	got = call(t, tools, "grep", map[string]any{"pattern": "^line", "max_matches": 100000}).Content
	if strings.Count(got, "long.txt:") != 500 {
		t.Errorf("hard cap = %d matches", strings.Count(got, "long.txt:"))
	}
	for _, bad := range []map[string]any{{"pattern": "("}, {"pattern": ""}, {"pattern": "a", "glob": "["}, {"pattern": strings.Repeat("a", 1001)}} {
		if res := call(t, tools, "grep", bad); !res.IsError {
			t.Errorf("grep %v = %+v", bad, res)
		}
	}
}

// A pattern whose counted repeats make a large program is refused, since
// a long line would keep it busy for minutes, and a search ends with its
// run.
func TestGrepIsBoundedInItsWork(t *testing.T) {
	f := sample(t)
	if err := f.Add("one-line.txt", []byte(strings.Repeat("ab", DefaultMaxFileBytes/2))); err != nil {
		t.Fatal(err)
	}
	if res := call(t, f.Tools(), "grep", map[string]any{"pattern": strings.Repeat("(.{0,900}x)?", 80) + "y"}); !res.IsError || !strings.Contains(res.Content, "too large") {
		t.Errorf("a pattern of 144,000 steps: %+v", res)
	}
	if res := call(t, f.Tools(), "grep", map[string]any{"pattern": `\b[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\b|error.{0,200}refused`}); res.IsError {
		t.Errorf("an ordinary pattern: %+v", res)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.grep(ended, json.RawMessage(`{"pattern":"a"}`)); !errors.Is(err, context.Canceled) {
		t.Errorf("a run that has ended: %v", err)
	}
}

func TestAddEnforcesTheCapsAndTheNameRule(t *testing.T) {
	f := NewFiles(10, 25)
	if err := f.Add("a.txt", []byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	if err := f.Add("b.txt", []byte("0123456789x")); !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("per file: %v", err)
	}
	f.Add("b.txt", []byte("0123456789"))
	if err := f.Add("c.txt", []byte("0123456")); !errors.Is(err, ErrSetFull) {
		t.Errorf("total: %v", err)
	}
	if err := f.Add("a.txt", nil); !errors.Is(err, ErrDuplicate) {
		t.Errorf("duplicate: %v", err)
	}
	for _, name := range []string{"/abs", "../x", "a/../b", "a//b", "", ".hidden", "a/", "with space", "a\\b"} {
		if err := f.Add(name, nil); !errors.Is(err, ErrBadFileName) {
			t.Errorf("Add(%q) = %v", name, err)
		}
	}
	if f.Total() != 20 || len(f.Names()) != 2 {
		t.Errorf("total %d names %v", f.Total(), f.Names())
	}
	content := []byte("x")
	f2 := NewFiles(0, 0)
	f2.Add("x", content)
	content[0] = 'y'
	if b, _ := f2.Get("x"); string(b) != "x" {
		t.Error("the set keeps the caller's slice")
	}
}

func TestHoldsFindsAnExcerptAcrossWhiteSpaceInItsFileAlone(t *testing.T) {
	f := sample(t)
	if err := f.Add("odd.txt", []byte("caf\xe9 closed\r\n\tat noon \xff\xfe\xfd end")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		file, excerpt string
		want          bool
	}{
		{"logs/api-1.log", "connection refused", true},
		{"logs/api-1.log", "  ERROR  connection\n refused\tretry ", true},
		{"alert.json", `"alertname": "KubePodCrashLooping", "pod": "api-1"`, true},
		{"odd.txt", "caf\uFFFD closed at noon", true},
		{"odd.txt", "noon \uFFFD\uFFFD\uFFFD end", true},
		{"odd.txt", "noon \uFFFD end", false},
		{"alert.json", "connection refused", false},
		{"logs/api-1.log", "connectionrefused", false},
		{"logs/api-1.log", "Connection Refused", false},
		{"logs/api-1.log", "", false},
		{"logs/api-1.log", " \n", false},
		{"absent.log", "start", false},
		{"/etc/passwd", "root", false},
	} {
		if got := f.Holds(c.file, c.excerpt); got != c.want {
			t.Errorf("Holds(%q, %q) = %v", c.file, c.excerpt, got)
		}
	}
}
