package agentkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"regexp/syntax"
	"sort"
	"strings"

	"github.com/bboxsys/platform/ai"
)

// Default caps of a file set: what a model reads in one run.
const (
	DefaultMaxFileBytes  = 128 * 1024
	DefaultMaxTotalBytes = 768 * 1024
)

// Bounds of the file tools' answers.
const (
	defaultReadLines = 2000
	maxReadLines     = 5000
	maxLineRunes     = 2000
	defaultMatches   = 100
	maxMatches       = 500
	grepLineRunes    = 500
	maxPatternBytes  = 1000
	// maxPatternSteps bounds what a pattern costs: matching takes time by
	// the instructions of its program and the length of a line, and one
	// line is matched whatever became of the run. At this size a line of
	// 128 KiB takes a second or two; counted repeats make a program large.
	maxPatternSteps = 2000
)

// Errors Files.Add returns; a caller notes the gap and goes on.
var (
	ErrFileTooLarge = errors.New("file is larger than the per-file cap")
	ErrSetFull      = errors.New("the file set's total cap is reached")
	ErrBadFileName  = errors.New("file name is not allowed")
	ErrDuplicate    = errors.New("file is already in the set")
)

// fileNameRE: segments of letters, digits, dot, dash and underscore joined
// by single slashes. Names are made by the agent's own code; the rule keeps
// a mistake there from producing a name that looks like a path elsewhere.
var fileNameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)

// Files is an in-memory set of named files, the only thing the file tools
// read. A name is a key in a map and nothing else: no name ever reaches the
// file system, so ../x or an absolute path simply finds nothing.
type Files struct {
	maxFile  int
	maxTotal int
	total    int
	files    map[string][]byte
}

// NewFiles returns an empty set. Zero caps mean DefaultMaxFileBytes and
// DefaultMaxTotalBytes.
func NewFiles(maxFileBytes, maxTotalBytes int) *Files {
	if maxFileBytes <= 0 {
		maxFileBytes = DefaultMaxFileBytes
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = DefaultMaxTotalBytes
	}
	return &Files{maxFile: maxFileBytes, maxTotal: maxTotalBytes, files: map[string][]byte{}}
}

// Add puts a file in the set. A file over the per-file cap, one that would
// pass the total cap, a second file of the same name and a name outside
// the rule are refused with an error and change nothing. Trimming to fit
// (keeping a log's end, say) is the caller's choice, before Add.
func (f *Files) Add(name string, content []byte) error {
	if !fileNameRE.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: %q", ErrBadFileName, name)
	}
	if _, dup := f.files[name]; dup {
		return fmt.Errorf("%w: %s", ErrDuplicate, name)
	}
	if len(content) > f.maxFile {
		return fmt.Errorf("%w: %s", ErrFileTooLarge, name)
	}
	if f.total+len(content) > f.maxTotal {
		return fmt.Errorf("%w: %s", ErrSetFull, name)
	}
	f.files[name] = append([]byte(nil), content...)
	f.total += len(content)
	return nil
}

// Get returns a file's content.
func (f *Files) Get(name string) ([]byte, bool) {
	b, ok := f.files[name]
	return b, ok
}

// Names returns the names, sorted.
func (f *Files) Names() []string {
	names := make([]string, 0, len(f.files))
	for n := range f.files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Total is the bytes held.
func (f *Files) Total() int { return f.total }

// MaxFileBytes is the per-file cap.
func (f *Files) MaxFileBytes() int { return f.maxFile }

// Holds says whether excerpt is in the named file, runs of white space
// taken as one space: the check of quoted evidence. An empty excerpt is in
// no file. What is not UTF-8 in the file counts as U+FFFD, as the model
// was shown it.
func (f *Files) Holds(name, excerpt string) bool {
	content, ok := f.files[name]
	needle := oneSpace(excerpt)
	if !ok || needle == "" {
		return false
	}
	// Each byte that is not UTF-8 is one U+FFFD, as JSON writes it.
	return strings.Contains(oneSpace(string([]rune(string(content)))), needle)
}

// oneSpace replaces each run of white space with one space, and drops it
// at the ends.
func oneSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// Tools returns the three read-only tools over the set: list_files,
// read_file and grep.
func (f *Files) Tools() []ai.Tool {
	return []ai.Tool{
		ai.NewTool("list_files", "List the files you can read, with their sizes in bytes and lines. These are the only files there are.",
			json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`), true, f.listFiles),
		ai.NewTool("read_file", "Read one file by its name as list_files gives it. Lines come numbered from 1. Use offset and limit to read a long file in parts.",
			json.RawMessage(`{"type":"object","properties":{`+
				`"path":{"type":"string","description":"The file's name, exactly as list_files gives it."},`+
				`"offset":{"type":"integer","minimum":1,"description":"The first line to read, from 1. Default 1."},`+
				`"limit":{"type":"integer","minimum":1,"maximum":5000,"description":"How many lines to read. Default 2000."}`+
				`},"required":["path"],"additionalProperties":false}`), true, f.readFile),
		ai.NewTool("grep", "Search the files for lines matching a regular expression (RE2 syntax). Answers file:line: text for each match.",
			json.RawMessage(`{"type":"object","properties":{`+
				`"pattern":{"type":"string","description":"An RE2 regular expression."},`+
				`"glob":{"type":"string","description":"Only files whose name matches this glob, for example *.json or logs/*. Default every file."},`+
				`"ignore_case":{"type":"boolean","description":"Match without regard to case."},`+
				`"max_matches":{"type":"integer","minimum":1,"maximum":500,"description":"Stop after this many matches. Default 100."}`+
				`},"required":["pattern"],"additionalProperties":false}`), true, f.grep),
	}
}

func lineCount(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte("\n"))
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

func splitLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + " [line cut]"
}

func (f *Files) listFiles(context.Context, json.RawMessage) (ai.Result, error) {
	names := f.Names()
	if len(names) == 0 {
		return ai.Result{Content: "(no files)"}, nil
	}
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "%s\t%d bytes\t%d lines\n", n, len(f.files[n]), lineCount(f.files[n]))
	}
	return ai.Result{Content: b.String()}, nil
}

// lookup finds a file by name. A name that is not in the set, whatever it
// spells, finds nothing; the answer does not echo the name.
func (f *Files) lookup(name string) ([]byte, ai.Result, bool) {
	b, ok := f.files[name]
	if !ok {
		return nil, ai.ErrorResult("no such file; list_files gives the names there are"), false
	}
	return b, ai.Result{}, true
}

func (f *Files) readFile(_ context.Context, input json.RawMessage) (ai.Result, error) {
	var in struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return ai.ErrorResult("input must be {\"path\": string, \"offset\": integer, \"limit\": integer}"), nil
	}
	content, res, ok := f.lookup(in.Path)
	if !ok {
		return res, nil
	}
	if in.Offset <= 0 {
		in.Offset = 1
	}
	if in.Limit <= 0 {
		in.Limit = defaultReadLines
	}
	in.Limit = min(in.Limit, maxReadLines)
	lines := splitLines(content)
	if len(lines) == 0 {
		return ai.Result{Content: "(empty file)"}, nil
	}
	if in.Offset > len(lines) {
		return ai.ErrorResult("offset %d is past the end: the file has %d lines", in.Offset, len(lines)), nil
	}
	end := min(in.Offset-1+in.Limit, len(lines))
	var b strings.Builder
	for i := in.Offset - 1; i < end; i++ {
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, cutRunes(lines[i], maxLineRunes))
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "[lines %d-%d of %d; read on with offset %d]\n", in.Offset, end, len(lines), end+1)
	}
	return ai.Result{Content: b.String()}, nil
}

// patternSteps is the size of the program of a pattern that compiles.
func patternSteps(pattern string) int {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return 0
	}
	prog, err := syntax.Compile(re.Simplify())
	if err != nil {
		return 0
	}
	return len(prog.Inst)
}

func (f *Files) grep(ctx context.Context, input json.RawMessage) (ai.Result, error) {
	var in struct {
		Pattern    string `json:"pattern"`
		Glob       string `json:"glob"`
		IgnoreCase bool   `json:"ignore_case"`
		MaxMatches int    `json:"max_matches"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return ai.ErrorResult("input must be {\"pattern\": string, \"glob\": string, \"ignore_case\": boolean, \"max_matches\": integer}"), nil
	}
	if in.Pattern == "" || len(in.Pattern) > maxPatternBytes {
		return ai.ErrorResult("pattern must be 1 to %d bytes", maxPatternBytes), nil
	}
	pattern := in.Pattern
	if in.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return ai.ErrorResult("pattern is not a valid RE2 expression: %v", err), nil
	}
	if patternSteps(pattern) > maxPatternSteps {
		return ai.ErrorResult("pattern is too large; use smaller repeat counts"), nil
	}
	if in.Glob != "" {
		if _, err := path.Match(in.Glob, ""); err != nil {
			return ai.ErrorResult("glob is malformed"), nil
		}
	}
	if in.MaxMatches <= 0 {
		in.MaxMatches = defaultMatches
	}
	in.MaxMatches = min(in.MaxMatches, maxMatches)
	var b strings.Builder
	found := 0
	for _, name := range f.Names() {
		if in.Glob != "" {
			if ok, _ := path.Match(in.Glob, name); !ok {
				continue
			}
		}
		for i, line := range splitLines(f.files[name]) {
			if err := ctx.Err(); err != nil {
				return ai.Result{}, err
			}
			if !re.MatchString(line) {
				continue
			}
			if found == in.MaxMatches {
				fmt.Fprintf(&b, "[stopped at %d matches; narrow the pattern or the glob]\n", found)
				return ai.Result{Content: b.String()}, nil
			}
			fmt.Fprintf(&b, "%s:%d: %s\n", name, i+1, cutRunes(line, grepLineRunes))
			found++
		}
	}
	if found == 0 {
		return ai.Result{Content: "(no matches)"}, nil
	}
	return ai.Result{Content: b.String()}, nil
}
