package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

func TestLanding_SignedInUsersGoToTheConsole(t *testing.T) {
	c := setupConsole(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string, signedIn bool) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", c.srv.URL+path, nil)
		if signedIn {
			v, _ := c.auth.Issue(webauth.Identity{Login: "tarun"})
			req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: v})
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header.Get("Location"), string(b)
	}
	if code, to, _ := get("/", true); code != http.StatusFound || to != "/console/" {
		t.Errorf("signed in /: %d %q", code, to)
	}
	if code, _, body := get("/", false); code != 200 || !strings.Contains(body, `href="/auth/login"`) {
		t.Errorf("signed out /: %d", code)
	}
	if code, _, body := get("/runs", true); code != 200 || !strings.Contains(body, "Probes") || !strings.Contains(body, `href="/console/"`) {
		t.Errorf("signed in /runs: %d", code)
	}
	if code, to, body := get("/runs", false); code != http.StatusFound || to != "/" || strings.Contains(body, "Probes") {
		t.Errorf("signed out /runs: %d %q", code, to)
	}
}
