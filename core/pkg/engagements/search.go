package engagements

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// Chunk is a searchable piece of a document or requirement.
type Chunk struct {
	Kind  string `json:"kind"` // doc | requirement | live (a delivery fact cited by the assistant)
	Ref   string `json:"ref"`  // document or requirement id
	Title string `json:"title"`
	N     int    `json:"n"` // chunk number within the source
	Text  string `json:"text"`
}

// Hit is a search result.
type Hit struct {
	Chunk
	Score float64 `json:"score"`
	// Label is how an assistant answer cites this source ("D1", "L2").
	Label string `json:"label,omitempty"`
}

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an and are as at be by for from has have how i in is it its of on or our that the this to we what when where which who will with you your can do does should would not no yes") {
		stop[w] = true
	}
}

func tokens(s string) []string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	out := f[:0]
	for _, w := range f {
		if len(w) > 1 && !stop[w] {
			out = append(out, w)
		}
	}
	return out
}

// chunkText splits text into ~800-character chunks on paragraph boundaries.
func chunkText(text string) []string {
	var out []string
	var cur strings.Builder
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		for len(para) > 1200 { // very long paragraph: hard split on a space
			cut := strings.LastIndex(para[:1000], " ")
			if cut < 200 {
				cut = 1000
			}
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			out = append(out, para[:cut])
			para = strings.TrimSpace(para[cut:])
		}
		if cur.Len() > 0 && cur.Len()+len(para) > 800 {
			out = append(out, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteString("\n\n")
		}
		cur.WriteString(para)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// rank scores chunks against a query with BM25 (k1=1.2, b=0.75). Titles
// count as part of each chunk.
func rank(chunks []Chunk, query string, k int) []Hit {
	q := tokens(query)
	if len(q) == 0 || len(chunks) == 0 {
		return []Hit{}
	}
	docs := make([][]string, len(chunks))
	df := map[string]int{}
	total := 0
	for i, c := range chunks {
		docs[i] = tokens(c.Title + " " + c.Text)
		total += len(docs[i])
		seen := map[string]bool{}
		for _, t := range docs[i] {
			if !seen[t] {
				df[t]++
				seen[t] = true
			}
		}
	}
	avg := float64(total) / float64(len(chunks))
	n := float64(len(chunks))
	hits := []Hit{}
	for i, d := range docs {
		tf := map[string]int{}
		for _, t := range d {
			tf[t]++
		}
		var s float64
		for _, t := range q {
			f := float64(tf[t])
			if f == 0 {
				// prefix match for plurals and stems (budget/budgets)
				for w, c := range tf {
					if len(t) >= 4 && (strings.HasPrefix(w, t) || strings.HasPrefix(t, w) && len(w) >= 4) {
						f += float64(c) * 0.7
					}
				}
			}
			if f == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(df[t])+0.5)/(float64(df[t])+0.5))
			s += idf * f * 2.2 / (f + 1.2*(0.25+0.75*float64(len(d))/avg))
		}
		if s > 0 {
			hits = append(hits, Hit{Chunk: chunks[i], Score: math.Round(s*1000) / 1000})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > k {
		hits = hits[:k]
	}
	if hits == nil {
		hits = []Hit{}
	}
	return hits
}
