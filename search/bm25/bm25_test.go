package bm25

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
)

func ids(r Result) []string {
	out := make([]string, len(r.Hits))
	for i, h := range r.Hits {
		out[i] = h.ID
	}
	return out
}

func mustAdd(t testing.TB, ix *Index, id string, fields ...string) {
	t.Helper()
	r := Record{ID: id}
	for _, f := range fields {
		r.Fields = append(r.Fields, Field{Text: f})
	}
	if err := ix.Add(r); err != nil {
		t.Fatal(err)
	}
}

func search(ix *Index, q string, o SearchOptions) Result {
	return ix.Search(ix.Parse(q), o)
}

func TestTokenize(t *testing.T) {
	var got []string
	for _, tok := range Tokenize("Set ai.allow_writes, then GET /api/v1/queue; portfolios! Ünïcode Straße") {
		got = append(got, fmt.Sprintf("%s@%d", tok.Term, tok.Pos))
	}
	want := "set@0 ai.allow_writes@1 ai@1 allow@2 write@3 then@4 get@5 api/v1/queue@6 api@6 v1@7 queue@8 portfolio@9 ünïcode@10 straße@11"
	if g := strings.Join(got, " "); g != want {
		t.Errorf("tokens:\n got %s\nwant %s", g, want)
	}
}

func TestWithoutStopWords(t *testing.T) {
	tok := WithoutStopWords(Tokenize, EnglishStopWords)
	var got []string
	for _, x := range tok("The cat is in this hat") {
		got = append(got, fmt.Sprintf("%s@%d", x.Term, x.Pos))
	}
	if g := strings.Join(got, " "); g != "cat@1 hat@5" {
		t.Errorf("got %s", g)
	}
	// Stop words neither need to be present nor count, but keep their
	// places in a phrase.
	ix := New(Options{Tokenizer: tok})
	mustAdd(t, ix, "story", "the cat in the hat")
	mustAdd(t, ix, "close", "cat hat")
	if got := ids(search(ix, `"cat in the hat"`, SearchOptions{})); !slices.Equal(got, []string{"story"}) {
		t.Errorf("stop word phrase: %v", got)
	}
	if r := search(ix, "where is the cat", SearchOptions{Match: All}); len(r.Hits) != 2 {
		t.Errorf("stop words required: %+v", r.Hits)
	}
}

func TestParse(t *testing.T) {
	cases := []struct{ in, want string }{
		{"rotate key", "rotate & key"},
		{`"rotate the key" vault`, `"rotate the key" & vault`},
		{"rotate -vault", "rotate & !vault"},
		{`rotate -"signing key"`, `rotate & !"signing key"`},
		{"kubernetes or k8s cluster", "(kubernete | k8s) & cluster"},
		{"a or b or c", "(a | b | c)"},
		{"or a or", "a"},
		{"a or -b", "a & !b"},
		{"ai.allow_writes", `"ai.allow_writes ai allow write"`},
		{"key key KEY", "key"},
		{"-- - x", "x"},
		{`"unclosed phrase`, `"unclosed phrase"`},
		{"", ""},
	}
	for _, c := range cases {
		if got := Parse(c.in, nil).String(); got != c.want {
			t.Errorf("Parse(%q) = %s, want %s", c.in, got, c.want)
		}
	}
	// Stop words leave gaps in a phrase.
	q := Parse(`"cat in the hat"`, WithoutStopWords(nil, EnglishStopWords))
	if got := q.String(); got != `"cat _ _ hat"` {
		t.Errorf("stop word phrase %s", got)
	}
	if !Parse("a -b", nil).HasExclusion() || Parse("a b", nil).HasExclusion() {
		t.Error("HasExclusion")
	}
}

func TestPhrase(t *testing.T) {
	ix := New(Options{})
	mustAdd(t, ix, "exact", "rotate the signing key every month")
	mustAdd(t, ix, "apart", "the key to rotate is the signing one")
	mustAdd(t, ix, "fields", "rotate the signing", "key every month")
	mustAdd(t, ix, "ident", "set ai.allow_writes to true")
	mustAdd(t, ix, "parts", "set ai allow writes to true")

	if got := ids(search(ix, `"signing key"`, SearchOptions{})); !slices.Equal(got, []string{"exact"}) {
		t.Errorf("phrase: %v", got)
	}
	// Words of the phrase in two fields, or apart, do not match it.
	if got := ids(search(ix, `"rotate the signing key"`, SearchOptions{})); !slices.Equal(got, []string{"exact"}) {
		t.Errorf("long phrase: %v", got)
	}
	// An identifier matches literally; its parts written apart do not.
	if got := ids(search(ix, "ai.allow_writes", SearchOptions{})); !slices.Equal(got, []string{"ident"}) {
		t.Errorf("identifier: %v", got)
	}
	// A quoted phrase of the parts matches both forms: the identifier's
	// parts are indexed at consecutive positions.
	got := ids(search(ix, `"allow writes"`, SearchOptions{}))
	slices.Sort(got)
	if !slices.Equal(got, []string{"ident", "parts"}) {
		t.Errorf("parts phrase: %v", got)
	}
	// A phrase occurring twice scores more than once.
	mustAdd(t, ix, "twice", "signing key here, and a signing key there, plus padding words")
	mustAdd(t, ix, "once", "signing key here, and a key that signs there, plus padding words")
	r := search(ix, `"signing key"`, SearchOptions{})
	if got := ids(r); len(got) != 3 || got[0] != "twice" {
		t.Errorf("phrase frequency: %v", r.Hits)
	}
}

func TestExclusionAndOr(t *testing.T) {
	ix := New(Options{})
	mustAdd(t, ix, "k8s", "deploy to the k8s cluster")
	mustAdd(t, ix, "kube", "deploy to the kubernetes cluster")
	mustAdd(t, ix, "nomad", "deploy to the nomad cluster")
	mustAdd(t, ix, "staging", "deploy to the kubernetes staging cluster")

	got := ids(search(ix, "kubernetes or k8s cluster", SearchOptions{Match: All}))
	slices.Sort(got)
	if !slices.Equal(got, []string{"k8s", "kube", "staging"}) {
		t.Errorf("or: %v", got)
	}
	// With partial matches kept, the record matching only "cluster" is last.
	r := search(ix, "kubernetes or k8s cluster", SearchOptions{})
	if len(r.Hits) != 4 || r.Hits[3].ID != "nomad" || r.Hits[3].All || !r.Hits[2].All {
		t.Errorf("or, all first: %+v", r.Hits)
	}
	got = ids(search(ix, "deploy -staging -nomad", SearchOptions{}))
	slices.Sort(got)
	if !slices.Equal(got, []string{"k8s", "kube"}) {
		t.Errorf("exclusion: %v", got)
	}
	if got := ids(search(ix, `cluster -"kubernetes staging"`, SearchOptions{})); slices.Contains(got, "staging") || len(got) != 3 {
		t.Errorf("phrase exclusion: %v", got)
	}
	// Only exclusions match nothing.
	if r := search(ix, "-nomad", SearchOptions{}); len(r.Hits) != 0 {
		t.Errorf("only exclusion: %v", r.Hits)
	}
}

func TestAllTermsFirst(t *testing.T) {
	ix := New(Options{})
	// "rotate" is rare and "vault" common, so a record with "rotate" many
	// times outscores the record with both words by BM25 alone.
	mustAdd(t, ix, "both", "vault rotate key, with a lot of other words around them to make it long")
	mustAdd(t, ix, "rotate", "rotate rotate rotate")
	for i := range 20 {
		mustAdd(t, ix, fmt.Sprintf("vault%02d", i), "vault")
	}
	q := ix.Parse("rotate vault")

	any := ix.Search(q, SearchOptions{Match: Any})
	if any.Hits[0].ID != "rotate" {
		t.Fatalf("test assumption: BM25 alone puts %q first", any.Hits[0].ID)
	}
	first := ix.Search(q, SearchOptions{})
	if first.Hits[0].ID != "both" || !first.Hits[0].All || first.Hits[1].ID != "rotate" || first.Hits[1].All {
		t.Errorf("all first: %+v", first.Hits[:2])
	}
	if first.Total != 22 || len(first.Hits) != 22 {
		t.Errorf("total %d hits %d", first.Total, len(first.Hits))
	}
	all := ix.Search(q, SearchOptions{Match: All})
	if got := ids(all); !slices.Equal(got, []string{"both"}) || all.Total != 1 {
		t.Errorf("all only: %v", got)
	}
	// The limit keeps the best, in the same order as without it.
	lim := ix.Search(q, SearchOptions{Limit: 5})
	if !slices.Equal(ids(lim), ids(first)[:5]) || lim.Total != 22 {
		t.Errorf("limit: %v vs %v", ids(lim), ids(first)[:5])
	}
	// Equal scores order by id.
	if got := ids(lim)[2:5]; !slices.Equal(got, []string{"vault00", "vault01", "vault02"}) {
		t.Errorf("ties: %v", got)
	}
}

func TestFieldWeights(t *testing.T) {
	ix := New(Options{})
	ix.Add(Record{ID: "title", Fields: []Field{{Text: "backup", Weight: 3}, {Text: "how the nightly job works and what it keeps"}}})
	ix.Add(Record{ID: "body", Fields: []Field{{Text: "nightly job", Weight: 3}, {Text: "backup how the job works and what it keeps"}}})
	if got := ids(search(ix, "backup", SearchOptions{})); got[0] != "title" {
		t.Errorf("weights: %v", got)
	}
}

// statsCheck recomputes what the index's stats must be from the records
// it holds.
func statsCheck(t *testing.T, ix *Index, recs map[string]string) {
	t.Helper()
	df := map[string]int{}
	total := 0
	for _, text := range recs {
		seen := map[string]bool{}
		for _, tok := range Tokenize(text) {
			total++
			if !seen[tok.Term] {
				seen[tok.Term] = true
				df[tok.Term]++
			}
		}
	}
	st := ix.Stats()
	if st.Records != len(recs) || ix.Len() != len(recs) {
		t.Fatalf("records %d, want %d", st.Records, len(recs))
	}
	if st.Terms != len(df) {
		t.Fatalf("terms %d, want %d", st.Terms, len(df))
	}
	want := 0.0
	if len(recs) > 0 {
		want = float64(total) / float64(len(recs))
	}
	if math.Abs(st.AvgLength-want) > 1e-9 {
		t.Fatalf("avg length %v, want %v", st.AvgLength, want)
	}
	for term, n := range df {
		if got := ix.DocFreq(term); got != n {
			t.Fatalf("df(%q) = %d, want %d", term, got, n)
		}
	}
	for id := range recs {
		if !ix.Has(id) {
			t.Fatalf("missing %q", id)
		}
	}
}

func TestAddReplaceRemove(t *testing.T) {
	ix := New(Options{})
	recs := map[string]string{}
	put := func(id, text string) {
		mustAdd(t, ix, id, text)
		recs[id] = text
	}
	put("a", "alpha beta gamma")
	put("b", "beta gamma delta delta")
	put("c", "gamma epsilon")
	statsCheck(t, ix, recs)

	put("b", "zeta")
	statsCheck(t, ix, recs)
	if ix.DocFreq("delta") != 0 || ix.DocFreq("zeta") != 1 {
		t.Error("replace left the old terms")
	}
	if got := ids(search(ix, "delta", SearchOptions{})); len(got) != 0 {
		t.Errorf("old text still matches: %v", got)
	}
	if got := ids(search(ix, "zeta", SearchOptions{})); !slices.Equal(got, []string{"b"}) {
		t.Errorf("new text: %v", got)
	}
	if !ix.Remove("a") || ix.Remove("a") {
		t.Error("remove result")
	}
	delete(recs, "a")
	statsCheck(t, ix, recs)
	if got := ids(search(ix, "alpha", SearchOptions{})); len(got) != 0 {
		t.Errorf("removed record matches: %v", got)
	}
	if err := ix.Add(Record{}); err == nil {
		t.Error("empty id accepted")
	}

	// Churn through enough replacements to compact lists and renumber
	// slots, checking stats and scores against a fresh index.
	rng := rand.New(rand.NewSource(1))
	words := strings.Fields("alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu")
	for i := range 6000 {
		id := fmt.Sprintf("r%03d", rng.Intn(300))
		if rng.Intn(5) == 0 {
			ix.Remove(id)
			delete(recs, id)
			continue
		}
		var b []string
		for range 1 + rng.Intn(8) {
			b = append(b, words[rng.Intn(len(words))])
		}
		put(id, strings.Join(b, " "))
		if i%1000 == 0 {
			statsCheck(t, ix, recs)
		}
	}
	statsCheck(t, ix, recs)
	fresh := New(Options{})
	for id, text := range recs {
		mustAdd(t, fresh, id, text)
	}
	for _, q := range []string{"alpha", "beta gamma", `"gamma delta"`, "kappa or mu -eta"} {
		a, b := search(ix, q, SearchOptions{}), search(fresh, q, SearchOptions{})
		if len(a.Hits) != len(b.Hits) {
			t.Fatalf("%q: %d hits, fresh %d", q, len(a.Hits), len(b.Hits))
		}
		for i := range a.Hits {
			if a.Hits[i].ID != b.Hits[i].ID || math.Abs(a.Hits[i].Score-b.Hits[i].Score) > 1e-9 {
				t.Fatalf("%q hit %d: %+v, fresh %+v", q, i, a.Hits[i], b.Hits[i])
			}
		}
	}
}

func TestMisspellings(t *testing.T) {
	ix := New(Options{})
	mustAdd(t, ix, "k1", "kubernetes cluster upgrade")
	mustAdd(t, ix, "k2", "kubernetes networking")
	mustAdd(t, ix, "r1", "receive a webhook")
	mustAdd(t, ix, "c1", "cluster upgrade notes")
	mustAdd(t, ix, "p1", "postgres replication")

	// Off by default.
	if r := search(ix, "kuberntes", SearchOptions{}); len(r.Hits) != 0 || r.Expanded != nil {
		t.Errorf("expanded without ExpandBelow: %+v", r)
	}
	r := search(ix, "kuberntes", SearchOptions{ExpandBelow: 10})
	got := ids(r)
	slices.Sort(got)
	if !slices.Equal(got, []string{"k1", "k2"}) {
		t.Errorf("two edits: %v", got)
	}
	if !slices.Equal(r.Expanded["kubernte"], []string{"kubernete"}) {
		t.Errorf("expanded %v", r.Expanded)
	}
	// A transposition is one edit.
	if got := ids(search(ix, "recieve", SearchOptions{ExpandBelow: 10})); !slices.Equal(got, []string{"r1"}) {
		t.Errorf("transposition: %v", got)
	}
	// The corrected word completes a match of every term, so that record
	// ranks first, ahead of one with only the spelled-right word.
	r = search(ix, "kuberntes upgrade", SearchOptions{ExpandBelow: 10})
	if len(r.Hits) == 0 || r.Hits[0].ID != "k1" || !r.Hits[0].All {
		t.Errorf("corrected all-terms: %+v", r.Hits)
	}
	// Enough exact matches: no expansion.
	if r := search(ix, "upgrade kubernetes", SearchOptions{ExpandBelow: 2}); r.Expanded != nil {
		t.Errorf("expanded with enough matches: %v", r.Expanded)
	}
	// An exclusion turns expansion off.
	if r := search(ix, "kuberntes -webhook", SearchOptions{ExpandBelow: 10}); len(r.Hits) != 0 || r.Expanded != nil {
		t.Errorf("expanded with exclusion: %+v", r)
	}
	// Short words are not expanded.
	if r := search(ix, "nots", SearchOptions{ExpandBelow: 10}); r.Expanded != nil {
		t.Errorf("short word expanded: %v", r.Expanded)
	}
	// An exact match outranks a variant's.
	mustAdd(t, ix, "typo", "kuberntes typo in the record")
	r = search(ix, "kuberntes", SearchOptions{ExpandBelow: 10})
	if len(r.Hits) != 3 || r.Hits[0].ID != "typo" {
		t.Errorf("exact first: %+v", r.Hits)
	}
	// Removing the last record with a word takes it out of the vocabulary.
	ix.Remove("p1")
	if r := search(ix, "postgress", SearchOptions{ExpandBelow: 10}); len(r.Hits) != 0 {
		t.Errorf("removed word still expands: %+v", r)
	}
}

func TestDistance(t *testing.T) {
	cases := []struct {
		a, b string
		k    int
		want int
	}{
		{"kitten", "sitting", 3, 3},
		{"kitten", "sitting", 2, 3},
		{"recieve", "receive", 2, 1},
		{"abc", "abc", 1, 0},
		{"abc", "", 3, 3},
		{"ca", "abc", 3, 3}, // optimal string alignment, not Damerau
		{"straße", "strasse", 2, 2},
	}
	for _, c := range cases {
		a, b := []rune(c.a), []rune(c.b)
		if got := newDistance(1).within(a, b, c.k); got != c.want {
			t.Errorf("within(%q, %q, %d) = %d, want %d", c.a, c.b, c.k, got, c.want)
		}
	}
}

func TestFilter(t *testing.T) {
	ix := New(Options{})
	for i := range 10 {
		mustAdd(t, ix, fmt.Sprintf("s%d", i), "shared words here")
	}
	asked := map[string]int{}
	r := search(ix, "shared words", SearchOptions{Limit: 3, Filter: func(id string) bool {
		asked[id]++
		return id[1]%2 == 0
	}})
	if got := ids(r); !slices.Equal(got, []string{"s0", "s2", "s4"}) || r.Total != 5 {
		t.Errorf("filter: %v total %d", got, r.Total)
	}
	for id, n := range asked {
		if n != 1 {
			t.Errorf("filter asked %d times about %s", n, id)
		}
	}
	// A filter refusing every record that matches leaves too few, and
	// expansion asks again only about the new records.
	r = search(ix, "sharred", SearchOptions{ExpandBelow: 10, Filter: func(id string) bool { return id == "s7" }})
	if got := ids(r); !slices.Equal(got, []string{"s7"}) {
		t.Errorf("filter with expansion: %v", got)
	}
}

func TestConcurrent(t *testing.T) {
	ix := New(Options{})
	for i := range 200 {
		mustAdd(t, ix, fmt.Sprintf("r%d", i), fmt.Sprintf("common word%d text %d", i%10, i))
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				r := search(ix, fmt.Sprintf(`common "word%d text" -nothing`, w), SearchOptions{Limit: 5, ExpandBelow: 3})
				for _, h := range r.Hits {
					if h.ID == "" {
						t.Error("empty hit")
						return
					}
				}
				search(ix, "comon wrd", SearchOptions{ExpandBelow: 100})
				ix.Stats()
			}
		}()
	}
	for i := range 3000 {
		id := fmt.Sprintf("r%d", i%300)
		if i%7 == 0 {
			ix.Remove(id)
		} else {
			mustAdd(t, ix, id, fmt.Sprintf("common word%d text %d", i%10, i))
		}
	}
	close(stop)
	wg.Wait()
}

// benchCorpus makes n short records over a vocabulary of made-up words
// with a Zipf-like spread.
func benchCorpus(n int) []Record {
	rng := rand.New(rand.NewSource(7))
	vocab := make([]string, 20000)
	letters := "abcdefghijklmnopqrstuvwxyz"
	for i := range vocab {
		b := make([]byte, 4+rng.Intn(8))
		for j := range b {
			b[j] = letters[rng.Intn(len(letters))]
		}
		vocab[i] = string(b)
	}
	zipf := rand.NewZipf(rng, 1.1, 1, uint64(len(vocab)-1))
	words := func(k int) string {
		w := make([]string, k)
		for i := range w {
			w[i] = vocab[zipf.Uint64()]
		}
		return strings.Join(w, " ")
	}
	out := make([]Record, n)
	for i := range out {
		out[i] = Record{ID: fmt.Sprintf("rec%06d", i), Fields: []Field{
			{Text: words(5), Weight: 3},
			{Text: words(3), Weight: 2},
			{Text: words(40), Weight: 1},
		}}
	}
	return out
}

func BenchmarkAdd100k(b *testing.B) {
	recs := benchCorpus(100000)
	b.ResetTimer()
	for range b.N {
		ix := New(Options{})
		for _, r := range recs {
			ix.Add(r)
		}
	}
}

func BenchmarkSearch100k(b *testing.B) {
	recs := benchCorpus(100000)
	ix := New(Options{})
	for _, r := range recs {
		ix.Add(r)
	}
	toks := Tokenize(recs[123].Fields[2].Text)
	queries := map[string]Query{
		"terms":     Terms(toks[0].Term, toks[1].Term, toks[2].Term),
		"phrase":    Query{Clauses: []Clause{{Any: []Phrase{{{Term: toks[3].Term}, {Term: toks[4].Term, Pos: 1}}}}}},
		"misspelt":  Terms("qwertyuiopz"),
		"exclusion": Query{Clauses: []Clause{{Any: []Phrase{{{Term: toks[0].Term}}}}, {Any: []Phrase{{{Term: toks[1].Term}}}, Not: true}}},
	}
	for name, q := range queries {
		b.Run(name, func(b *testing.B) {
			for range b.N {
				ix.Search(q, SearchOptions{Limit: 10, ExpandBelow: 10})
			}
		})
	}
}

// BenchmarkSearchGroups100k is BenchmarkSearch100k's index with its
// records in three groups of 60, 30 and 10 percent, searched as every
// group (nil) and as each group alone.
func BenchmarkSearchGroups100k(b *testing.B) {
	recs := benchCorpus(100000)
	ix := New(Options{})
	for i, r := range recs {
		switch {
		case i%10 < 6:
			r.Group = "a"
		case i%10 < 9:
			r.Group = "b"
		default:
			r.Group = "c"
		}
		ix.Add(r)
	}
	toks := Tokenize(recs[123].Fields[2].Text)
	queries := map[string]Query{
		"terms":    Terms(toks[0].Term, toks[1].Term, toks[2].Term),
		"phrase":   Query{Clauses: []Clause{{Any: []Phrase{{{Term: toks[3].Term}, {Term: toks[4].Term, Pos: 1}}}}}},
		"misspelt": Terms("qwertyuiopz"),
	}
	for name, q := range queries {
		for _, groups := range [][]string{nil, {"a"}, {"c"}} {
			b.Run(fmt.Sprintf("%s/%v", name, groups), func(b *testing.B) {
				for range b.N {
					ix.Search(q, SearchOptions{Limit: 10, ExpandBelow: 10, Groups: groups})
				}
			})
		}
	}
}

func BenchmarkVariants(b *testing.B) {
	ix := New(Options{})
	rng := rand.New(rand.NewSource(3))
	letters := "abcdefghijklmnopqrstuvwxyz"
	for ix.Stats().Terms < 300000 {
		var text []string
		for range 100 {
			w := make([]byte, 3+rng.Intn(10))
			for j := range w {
				w[j] = letters[rng.Intn(len(letters))]
			}
			text = append(text, string(w))
		}
		ix.Add(Record{ID: fmt.Sprint(ix.Len()), Fields: []Field{{Text: strings.Join(text, " ")}}})
	}
	for _, w := range []string{"kubernetes", "receive", "deployment"} {
		b.Run(w, func(b *testing.B) {
			for range b.N {
				ix.read().variants(w, &view{})
			}
		})
	}
}
