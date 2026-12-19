package ask

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
)

// model replies with the next canned answer and keeps every prompt.
type model struct {
	replies []string
	prompts [][]llm.ChatMessage
	local   bool
}

func (m *model) Name() string                { return "fake" }
func (m *model) Ready(context.Context) error { return nil }
func (m *model) Chat(_ context.Context, msgs []llm.ChatMessage) (string, error) {
	m.prompts = append(m.prompts, msgs)
	if len(m.replies) == 0 {
		return "", errors.New("no more replies")
	}
	r := m.replies[0]
	m.replies = m.replies[1:]
	return r, nil
}

// data is a fake connection with one table.
type data struct {
	queries []string
	vias    []string
	fail    map[string]error
}

func (d *data) Catalog(context.Context, string) (connectors.Catalog, error) {
	return connectors.Catalog{
		Kind:  connectors.Kind{ID: "postgres", Title: "PostgreSQL", Language: "PostgreSQL SQL"},
		Notes: "Revenue is the sum of order_items.quantity * unit_price.",
		Tables: []connectors.CatalogTable{{
			Table:   connectors.Table{Schema: "sales", Name: "orders", Type: "table", Rows: 5000, Comment: "One row per order"},
			Columns: []connectors.Column{{Name: "id", Type: "bigint", Key: true}, {Name: "region", Type: "text"}},
		}},
	}, nil
}

func (d *data) QueryWith(_ context.Context, _ string, q string, rows int, _ string, detail map[string]string) (connectors.Result, error) {
	d.queries = append(d.queries, q)
	d.vias = append(d.vias, detail["via"])
	if err := d.fail[q]; err != nil {
		return connectors.Result{}, fmt.Errorf("%w: %v", connectors.ErrDatabase, err)
	}
	v1, v2 := "North", "120"
	return connectors.Result{
		Columns: []connectors.ResultColumn{{Name: "region"}, {Name: "orders"}},
		Rows:    [][]*string{{&v1, &v2}},
	}, nil
}

func newAsk(m *model, d *data) *Assistant {
	return &Assistant{Data: d, LLM: m, Local: func(context.Context, llm.Provider) bool { return m.local }}
}

func TestAsk_WritesReadOnlySQLAndRunsItAudited(t *testing.T) {
	m := &model{replies: []string{"Here you go:\n```sql\nSELECT region, count(*) AS orders FROM sales.orders GROUP BY region;\n```"}}
	d := &data{}
	a, err := newAsk(m, d).Ask(context.Background(), "c1", "How many orders per region?", "fde@acme")
	if err != nil {
		t.Fatal(err)
	}
	if a.SQL != "SELECT region, count(*) AS orders FROM sales.orders GROUP BY region" {
		t.Fatalf("SQL = %q", a.SQL)
	}
	if a.Result == nil || len(a.Result.Rows) != 1 || a.Error != "" {
		t.Fatalf("answer = %+v", a)
	}
	if d.vias[0] != "assistant" {
		t.Fatalf("query was not marked as the assistant's: %v", d.vias)
	}
	// The prompt carries the schema and the business notes, never rows.
	p := m.prompts[0][0].Content + m.prompts[0][1].Content
	for _, want := range []string{"sales.orders", "region text", "One row per order", "Revenue is the sum", "PostgreSQL SQL", "How many orders per region?"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

func TestAsk_SummarisesRowsOnlyWithALocalModel(t *testing.T) {
	q := "```sql\nSELECT 1\n```"
	m := &model{replies: []string{q}}
	a, err := newAsk(m, &data{}).Ask(context.Background(), "c1", "q?", "x")
	if err != nil {
		t.Fatal(err)
	}
	if a.Summary != "" || len(m.prompts) != 1 || !strings.Contains(a.Note, "not sent") {
		t.Fatalf("cloud model: summary %q, %d calls, note %q", a.Summary, len(m.prompts), a.Note)
	}

	m = &model{replies: []string{q, "North has 120 orders."}, local: true}
	a, err = newAsk(m, &data{}).Ask(context.Background(), "c1", "q?", "x")
	if err != nil {
		t.Fatal(err)
	}
	if a.Summary != "North has 120 orders." || !strings.Contains(m.prompts[1][1].Content, "North\t120") {
		t.Fatalf("local model: summary %q", a.Summary)
	}
}

func TestAsk_RetriesOnceWithTheDatabaseError(t *testing.T) {
	bad, good := "SELECT regoin FROM sales.orders", "SELECT region FROM sales.orders"
	m := &model{replies: []string{"```sql\n" + bad + "\n```", "```sql\n" + good + "\n```"}}
	d := &data{fail: map[string]error{bad: errors.New(`column "regoin" does not exist`)}}
	a, err := newAsk(m, d).Ask(context.Background(), "c1", "regions?", "x")
	if err != nil {
		t.Fatal(err)
	}
	if a.SQL != good || a.Error != "" || len(d.queries) != 2 {
		t.Fatalf("answer %+v, queries %v", a, d.queries)
	}
	if !strings.Contains(m.prompts[1][len(m.prompts[1])-1].Content, `column "regoin" does not exist`) {
		t.Fatal("the retry did not tell the model what went wrong")
	}

	// A second failure is returned as the answer's error, with the SQL, so
	// the person can fix it by hand.
	m = &model{replies: []string{"```sql\n" + bad + "\n```", "```sql\n" + bad + "\n```"}}
	a, err = newAsk(m, d).Ask(context.Background(), "c1", "regions?", "x")
	if err != nil || a.SQL != bad || !strings.Contains(a.Error, "regoin") || a.Result != nil {
		t.Fatalf("answer %+v err %v", a, err)
	}
}

func TestAsk_NoSQLInTheReply(t *testing.T) {
	m := &model{replies: []string{"I cannot answer that from these tables.", "Still no."}}
	d := &data{}
	a, err := newAsk(m, d).Ask(context.Background(), "c1", "What is the weather?", "x")
	if err != nil {
		t.Fatal(err)
	}
	if a.SQL != "" || a.Error == "" || len(d.queries) != 0 {
		t.Fatalf("answer %+v", a)
	}
}

func TestAsk_NoModel(t *testing.T) {
	for _, a := range []*Assistant{{Data: &data{}}, {Data: &data{}, LLM: &llm.Switch{}}} {
		if _, err := a.Ask(context.Background(), "c1", "q?", "x"); !errors.Is(err, ErrNoModel) {
			t.Fatalf("err = %v, want ErrNoModel", err)
		}
	}
	if _, err := (&Assistant{Data: &data{}, LLM: &model{}}).Ask(context.Background(), "c1", "  ", "x"); !errors.Is(err, connectors.ErrInvalid) {
		t.Fatalf("empty question: %v", err)
	}
}

func TestExtractSQL(t *testing.T) {
	cases := map[string]string{
		"```sql\nSELECT 1;\n```":                            "SELECT 1",
		"```SQL\nWITH a AS (SELECT 1) SELECT * FROM a\n```": "WITH a AS (SELECT 1) SELECT * FROM a",
		"```\nSELECT 2\n```":                                "SELECT 2",
		"SELECT 3;":                                         "SELECT 3",
		"Sure! SELECT 4":                                    "",
		"```sql\nSELECT 1;\nDROP TABLE x;\n```":             "SELECT 1;\nDROP TABLE x",
	}
	for in, want := range cases {
		if got := extractSQL(in); got != want {
			t.Errorf("extractSQL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSuggestTiles_KeepsOnlyQueriesThatRun(t *testing.T) {
	reply := "```json\n[" +
		`{"title":"Orders by region","query":"SELECT region, count(*) FROM sales.orders GROUP BY 1","chart":"bar"},` +
		`{"title":"Broken","query":"SELECT nope","chart":"bar"},` +
		`{"title":"Pie","query":"SELECT 1","chart":"pie"},` +
		`{"title":"Total orders","query":"SELECT count(*) FROM sales.orders","chart":"number"}` +
		"]\n```"
	m := &model{replies: []string{reply}}
	d := &data{fail: map[string]error{"SELECT nope": errors.New("column nope does not exist")}}
	tiles, err := newAsk(m, d).SuggestTiles(context.Background(), "c1", "x")
	if err != nil {
		t.Fatal(err)
	}
	if len(tiles) != 2 || tiles[0].Title != "Orders by region" || tiles[1].Chart != "number" {
		t.Fatalf("tiles = %+v", tiles)
	}
	for _, v := range d.vias {
		if v != "assistant" {
			t.Fatal("dry runs were not marked as the assistant's")
		}
	}
}

func TestDescribe_DraftsNotesFromTheSchema(t *testing.T) {
	m := &model{replies: []string{"  Acme Retail sells products to customers in four regions.  "}}
	notes, err := newAsk(m, &data{}).Describe(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	if notes != "Acme Retail sells products to customers in four regions." {
		t.Fatalf("notes = %q", notes)
	}
	if !strings.Contains(m.prompts[0][1].Content, "sales.orders") {
		t.Fatal("prompt lacks the schema")
	}
}
