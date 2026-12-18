package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeAsker struct {
	token, model, system, prompt string
	err                          error
}

func (f *fakeAsker) Healthy(context.Context) error { return nil }
func (f *fakeAsker) Ask(_ context.Context, token, model, system, prompt string) (string, error) {
	f.token, f.model, f.system, f.prompt = token, model, system, prompt
	if f.err != nil {
		return "", f.err
	}
	return "  Four.  ", nil
}

func setup(t *testing.T, key string) (*fakeAsker, *httptest.Server) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gho_good" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"login":"maya-gh"}`))
	}))
	t.Cleanup(gh.Close)
	f := &fakeAsker{}
	b := &bridge{ask: f, key: key, githubAPI: gh.URL, client: gh.Client(), timeout: time.Minute}
	srv := httptest.NewServer(b.routes())
	t.Cleanup(srv.Close)
	return f, srv
}

func call(t *testing.T, method, url, body string, hdr map[string]string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestChatCompletionAsThePerson(t *testing.T) {
	f, srv := setup(t, "")
	body := `{"model":"","messages":[{"role":"system","content":"Answer from the documents."},{"role":"user","content":"2+2?"}]}`
	code, out := call(t, "POST", srv.URL+"/v1/chat/completions", body, map[string]string{"Authorization": "Bearer gho_good"})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if f.token != "gho_good" || f.model != "auto" || f.system != "Answer from the documents." || f.prompt != "2+2?" {
		t.Fatalf("%+v", f)
	}
	msg := out["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "Four." || msg["role"] != "assistant" {
		t.Fatalf("%v", out)
	}
}

func TestEarlierTurnsGoIntoThePrompt(t *testing.T) {
	sys, p := flatten([]message{{"system", "S1"}, {"user", "a"}, {"assistant", "b"}, {"user", "c"}, {"system", "S2"}})
	if sys != "S1\n\nS2" || !strings.Contains(p, "User: a\n\nAssistant: b\n\nUser: c") || !strings.HasSuffix(p, "Reply to the last user message.") {
		t.Fatalf("%q %q", sys, p)
	}
}

func TestRefusals(t *testing.T) {
	f, srv := setup(t, "s3cret")
	ok := map[string]string{"Authorization": "Bearer gho_good", "X-Copilot-Bridge-Key": "s3cret"}
	chat := `{"messages":[{"role":"user","content":"hi"}]}`
	if code, _ := call(t, "POST", srv.URL+"/v1/chat/completions", chat, map[string]string{"Authorization": "Bearer gho_good"}); code != 403 {
		t.Fatalf("no bridge key: %d", code)
	}
	if code, _ := call(t, "POST", srv.URL+"/v1/chat/completions", chat, map[string]string{"X-Copilot-Bridge-Key": "s3cret"}); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := call(t, "POST", srv.URL+"/v1/chat/completions", `{"messages":[{"role":"system","content":"x"}]}`, ok); code != 400 {
		t.Fatalf("no question: %d", code)
	}
	f.err = errAuth
	if code, out := call(t, "POST", srv.URL+"/v1/chat/completions", chat, ok); code != 401 || !strings.Contains(out["error"].(map[string]any)["message"].(string), "Copilot licence") {
		t.Fatalf("licence: %d %v", code, out)
	}
	if code, out := call(t, "GET", srv.URL+"/v1/whoami", "", ok); code != 200 || out["githubLogin"] != "maya-gh" {
		t.Fatalf("whoami: %d %v", code, out)
	}
	bad := map[string]string{"Authorization": "Bearer gho_bad", "X-Copilot-Bridge-Key": "s3cret"}
	if code, _ := call(t, "GET", srv.URL+"/v1/whoami", "", bad); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	if code, _ := call(t, "GET", srv.URL+"/healthz", "", nil); code != 200 {
		t.Fatalf("health: %d", code)
	}
}

func TestClassify(t *testing.T) {
	for _, s := range []string{"HTTP 401 Unauthorized", "user has no Copilot subscription"} {
		if err := classify(errString(s)); !strings.Contains(err.Error(), "Copilot licence") {
			t.Errorf("%s: %v", s, err)
		}
	}
	if err := classify(errString("model not found")); strings.Contains(err.Error(), "licence") {
		t.Error(err)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
