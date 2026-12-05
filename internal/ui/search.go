package ui

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/FoamScience/beads-tui/internal/bd"
)

// searchIndex ranks issues with BM25 over title, description and notes. Rows whose
// picker label contains the raw query (id, title or label substring) come first, so
// everything the old substring filter found still leads, followed by body matches.
type searchIndex struct {
	ids    []string
	query  []map[string]float64       // per issue: its title, description and notes as term counts, the query for alike
	heads  []string                   // lowercased picker row per issue, for substring hits
	tf     map[string]map[int]float64 // term -> issue index -> weighted term frequency
	length []float64
	vocab  []string // sorted terms, for prefix expansion of the last query word
	avgLen float64
}

const (
	bm25K1      = 1.5
	bm25B       = 0.75
	titleWeight = 2.0
	alikeTerms  = 48 // an alike query keeps only its terms with the highest count*idf
)

func newSearchIndex(issues []*bd.Issue, heads []string) *searchIndex {
	x := &searchIndex{ids: make([]string, len(issues)), query: make([]map[string]float64, len(issues)), heads: make([]string, len(issues)), tf: map[string]map[int]float64{}, length: make([]float64, len(issues))}
	for i, is := range issues {
		x.ids[i], x.query[i] = is.ID, map[string]float64{}
		for _, text := range []string{is.Title, is.Description, is.Notes} {
			for _, t := range searchTokens(text) {
				x.query[i][t]++
			}
		}
		x.heads[i] = strings.ToLower(heads[i])
		x.add(i, is.Title, titleWeight)
		x.add(i, is.Description, 1)
		x.add(i, is.Notes, 1)
		x.avgLen += x.length[i]
	}
	if len(issues) > 0 {
		x.avgLen /= float64(len(issues))
	}
	x.vocab = make([]string, 0, len(x.tf))
	for t := range x.tf {
		x.vocab = append(x.vocab, t)
	}
	sort.Strings(x.vocab)
	return x
}

func (x *searchIndex) add(doc int, text string, w float64) {
	for _, t := range searchTokens(text) {
		m := x.tf[t]
		if m == nil {
			m = map[int]float64{}
			x.tf[t] = m
		}
		m[doc] += w
		x.length[doc] += w
	}
}

// searchTokens lowercases and splits on anything that is not a letter or digit.
func searchTokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// rank returns issue indices best first: substring hits on the row, then BM25 body
// hits; issues matching neither are left out. An empty query keeps every issue in order.
func (x *searchIndex) rank(q string) []int {
	typing := !strings.HasSuffix(q, " ") // the last word is still being typed, so it matches as a prefix
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		all := make([]int, len(x.heads))
		for i := range all {
			all[i] = i
		}
		return all
	}
	words := searchTokens(q)
	var prefix string
	if typing && len(words) > 0 {
		words, prefix = words[:len(words)-1], words[len(words)-1]
	}
	counts := map[string]float64{}
	for _, w := range words {
		counts[w]++
	}
	scores := x.score(counts, prefix)
	var out []int
	hit := map[int]bool{}
	for i, h := range x.heads {
		if strings.Contains(h, q) {
			hit[i] = true
		}
		if hit[i] || scores[i] > 0 {
			out = append(out, i)
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		if hit[out[a]] != hit[out[b]] {
			return hit[out[a]]
		}
		return scores[out[a]] > scores[out[b]]
	})
	return out
}

// score sums BM25 over the query terms, each weighted by its count in the query, in sorted
// term order so near ties come out the same every time; prefix, if set, is one more term that
// matches every indexed term starting with it.
func (x *searchIndex) score(counts map[string]float64, prefix string) map[int]float64 {
	scores := map[int]float64{}
	add := func(postings map[int]float64, c float64) {
		if len(postings) == 0 {
			return
		}
		idf := x.idf(len(postings))
		for doc, tf := range postings {
			norm := bm25K1 * (1 - bm25B + bm25B*x.length[doc]/x.avgLen)
			scores[doc] += c * idf * tf * (bm25K1 + 1) / (tf + norm)
		}
	}
	for _, w := range slices.Sorted(maps.Keys(counts)) {
		add(x.tf[w], counts[w])
	}
	if prefix != "" {
		add(x.prefixPostings(prefix), 1)
	}
	return scores
}

func (x *searchIndex) idf(df int) float64 {
	return math.Log(1 + (float64(len(x.heads))-float64(df)+0.5)/(float64(df)+0.5))
}

// alike ranks every other issue against doc's whole text (title, description, notes) as the
// query, bounded to its alikeTerms most telling terms.
func (x *searchIndex) alike(doc int) []int {
	q := x.query[doc]
	weight := func(t string) float64 { return q[t] * x.idf(len(x.tf[t])) }
	terms := slices.SortedFunc(maps.Keys(q), func(s, t string) int {
		if c := cmp.Compare(weight(t), weight(s)); c != 0 {
			return c
		}
		return strings.Compare(s, t)
	})
	counts := map[string]float64{}
	for _, t := range terms[:min(alikeTerms, len(terms))] {
		counts[t] = q[t]
	}
	scores := x.score(counts, "")
	out := make([]int, 0, len(scores))
	for i, sc := range scores {
		if i != doc && sc > 0 {
			out = append(out, i)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if scores[out[a]] != scores[out[b]] {
			return scores[out[a]] > scores[out[b]]
		}
		return out[a] < out[b]
	})
	return out
}

// related keeps doc's top n alike issues whose own alike list ranks doc within rev: a hub that
// resembles everything ranks doc far down its own list and is dropped. Only the top n get the
// reverse query, so this costs n+1 queries whatever the size of the index.
func (x *searchIndex) related(doc, n, rev int) []int {
	top := x.alike(doc)
	top = top[:min(n, len(top))]
	kept := top[:0:0]
	for _, c := range top {
		back := x.alike(c)
		if i := slices.Index(back, doc); i >= 0 && i < rev {
			kept = append(kept, c)
		}
	}
	return kept
}

// prefixPostings merges the postings of every term starting with p, so the word still
// being typed matches as a prefix.
func (x *searchIndex) prefixPostings(p string) map[int]float64 {
	lo := sort.SearchStrings(x.vocab, p)
	hi := lo
	for hi < len(x.vocab) && strings.HasPrefix(x.vocab[hi], p) {
		hi++
	}
	if hi-lo == 1 {
		return x.tf[x.vocab[lo]]
	}
	merged := map[int]float64{}
	for _, t := range x.vocab[lo:hi] {
		for doc, tf := range x.tf[t] {
			merged[doc] += tf
		}
	}
	return merged
}
