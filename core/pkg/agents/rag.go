package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Passage is a piece of a document in the index.
type Passage struct {
	Scope string `json:"scope"` // engagement id: search never crosses scopes
	Doc   string `json:"doc"`   // document id or name
	N     int    `json:"n"`     // passage number within the document
	Text  string `json:"text"`
}

// Hit is a search result with its score and a citation label.
type Hit struct {
	Passage
	Score float64 `json:"score"`
	Label string  `json:"label"` // S1, S2... for citations in answers
}

// Embedder turns text into vectors. The default build uses keyword search
// only; OllamaEmbedder adds local semantic search at no per-token cost.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float64, error)
}

// Index is a hybrid retrieval index: BM25 keyword scores, blended with
// cosine similarity when an Embedder is set. It is safe for concurrent use.
type Index struct {
	Embedder Embedder
	// Alpha weights semantic against keyword scores (default 0.5).
	Alpha float64

	mu   sync.RWMutex
	ps   []Passage
	toks [][]string
	vecs [][]float64
}

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an and are as at be by for from has have how i in is it its of on or our that the this to we what when where which who will with you your can do does should would not no yes must shall") {
		stop[w] = true
	}
}

// Tokens lower-cases and splits text, dropping stop words.
func Tokens(s string) []string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	out := f[:0]
	for _, w := range f {
		if len(w) > 1 && !stop[w] {
			out = append(out, w)
		}
	}
	return out
}

// Chunk splits text into passages of about size characters on paragraph
// and sentence boundaries, overlapping by one sentence for context.
func Chunk(text string, size int) []string {
	if size <= 0 {
		size = 800
	}
	var out []string
	var cur strings.Builder
	last := ""
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
		if last != "" {
			cur.WriteString(last + " ")
		}
	}
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		para = strings.Join(strings.Fields(para), " ")
		if para == "" {
			continue
		}
		for _, s := range splitSentences(para) {
			if cur.Len()+len(s) > size && cur.Len() > len(last)+1 {
				flush()
			}
			cur.WriteString(s + " ")
			last = s
			if len(last) > size/3 {
				last = ""
			}
		}
		cur.WriteString("\n")
	}
	last = ""
	flush()
	return out
}

func splitSentences(p string) []string {
	var out []string
	start := 0
	for i := 0; i < len(p)-1; i++ {
		if (p[i] == '.' || p[i] == '!' || p[i] == '?') && p[i+1] == ' ' {
			out = append(out, p[start:i+1])
			start = i + 2
		}
	}
	if start < len(p) {
		out = append(out, p[start:])
	}
	return out
}

// Add indexes a document's text for a scope, replacing any earlier version
// of the same document.
func (x *Index) Add(ctx context.Context, scope, doc, text string) (int, error) {
	if scope == "" || doc == "" {
		return 0, fmt.Errorf("%w: a document needs a scope and a name", ErrInput)
	}
	chunks := Chunk(text, 800)
	var vecs [][]float64
	if x.Embedder != nil && len(chunks) > 0 {
		v, err := x.Embedder.Embed(ctx, chunks)
		if err != nil {
			return 0, fmt.Errorf("agents: embedding %s: %w", doc, err)
		}
		vecs = v
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.removeLocked(scope, doc)
	for i, c := range chunks {
		x.ps = append(x.ps, Passage{Scope: scope, Doc: doc, N: i + 1, Text: c})
		x.toks = append(x.toks, Tokens(doc+" "+c))
		var v []float64
		if vecs != nil && i < len(vecs) {
			v = vecs[i]
		}
		x.vecs = append(x.vecs, v)
	}
	return len(chunks), nil
}

// Remove drops a document.
func (x *Index) Remove(scope, doc string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.removeLocked(scope, doc)
}

func (x *Index) removeLocked(scope, doc string) {
	j := 0
	for i := range x.ps {
		if x.ps[i].Scope == scope && x.ps[i].Doc == doc {
			continue
		}
		x.ps[j], x.toks[j], x.vecs[j] = x.ps[i], x.toks[i], x.vecs[i]
		j++
	}
	x.ps, x.toks, x.vecs = x.ps[:j], x.toks[:j], x.vecs[:j]
}

// Search returns the k best passages in one scope.
func (x *Index) Search(ctx context.Context, scope, query string, k int) ([]Hit, error) {
	if k <= 0 {
		k = 5
	}
	q := Tokens(query)
	x.mu.RLock()
	var idx []int
	for i, p := range x.ps {
		if p.Scope == scope {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 || (len(q) == 0 && x.Embedder == nil) {
		x.mu.RUnlock()
		return []Hit{}, nil
	}
	// BM25 over this scope only
	df := map[string]int{}
	total := 0
	for _, i := range idx {
		total += len(x.toks[i])
		seen := map[string]bool{}
		for _, t := range x.toks[i] {
			if !seen[t] {
				df[t]++
				seen[t] = true
			}
		}
	}
	n := float64(len(idx))
	avg := float64(total) / n
	kw := make([]float64, len(idx))
	maxKW := 0.0
	for j, i := range idx {
		tf := map[string]int{}
		for _, t := range x.toks[i] {
			tf[t]++
		}
		dl := float64(len(x.toks[i]))
		for _, t := range q {
			f := float64(tf[t])
			if f == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(df[t])+0.5)/(float64(df[t])+0.5))
			kw[j] += idf * f * 2.2 / (f + 1.2*(0.25+0.75*dl/avg))
		}
		maxKW = math.Max(maxKW, kw[j])
	}
	ps := make([]Passage, len(idx))
	vecs := make([][]float64, len(idx))
	for j, i := range idx {
		ps[j], vecs[j] = x.ps[i], x.vecs[i]
	}
	x.mu.RUnlock()

	sem := make([]float64, len(idx))
	useSem := false
	if x.Embedder != nil {
		if qv, err := x.Embedder.Embed(ctx, []string{query}); err == nil && len(qv) == 1 {
			for j, v := range vecs {
				if v != nil {
					sem[j] = math.Max(0, cosine(qv[0], v))
					useSem = true
				}
			}
		}
	}
	alpha := x.Alpha
	if alpha <= 0 || alpha >= 1 {
		alpha = 0.5
	}
	hits := []Hit{}
	for j := range idx {
		s := 0.0
		if maxKW > 0 {
			s = kw[j] / maxKW
		}
		if useSem {
			s = (1-alpha)*s + alpha*sem[j]
		}
		if s <= 0.05 {
			continue
		}
		hits = append(hits, Hit{Passage: ps[j], Score: math.Round(s*1000) / 1000})
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].Score != hits[b].Score {
			return hits[a].Score > hits[b].Score
		}
		if hits[a].Doc != hits[b].Doc {
			return hits[a].Doc < hits[b].Doc
		}
		return hits[a].N < hits[b].N
	})
	if len(hits) > k {
		hits = hits[:k]
	}
	for i := range hits {
		hits[i].Label = fmt.Sprintf("S%d", i+1)
	}
	return hits, nil
}

func cosine(a, b []float64) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// Context formats hits for a model prompt, with citation labels.
func Context(hits []Hit) string {
	var b strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&b, "[%s] %s (part %d):\n%s\n\n", h.Label, h.Doc, h.N, h.Text)
	}
	return b.String()
}

// OllamaEmbedder embeds with a local Ollama model (for example
// nomic-embed-text): no data leaves the machine and nothing is billed.
type OllamaEmbedder struct {
	URL    string // default http://localhost:11434
	Model  string // default nomic-embed-text
	Client *http.Client
}

// Embed calls Ollama's /api/embed.
func (o OllamaEmbedder) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	url := o.URL
	if url == "" {
		url = "http://localhost:11434"
	}
	model := o.Model
	if model == "" {
		model = "nomic-embed-text"
	}
	c := o.Client
	if c == nil {
		c = &http.Client{Timeout: 60 * time.Second}
	}
	body, _ := json.Marshal(map[string]any{"model": model, "input": texts})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(url, "/")+"/api/embed", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("agents: Ollama is not reachable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("agents: Ollama embed returned %s", resp.Status)
	}
	var out struct {
		Embeddings [][]float64 `json:"embeddings"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if len(out.Embeddings) != len(texts) {
		return nil, fmt.Errorf("agents: Ollama returned %d embeddings for %d texts", len(out.Embeddings), len(texts))
	}
	return out.Embeddings, nil
}
