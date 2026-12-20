package webauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLogoutRefusesAnotherSite(t *testing.T) {
	a := &Authenticator{}
	for origin, want := range map[string]int{"": 204, "http://example.test": 204, "http://evil.example": 403} {
		r := httptest.NewRequest("POST", "http://example.test/auth/logout", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		a.Logout(w, r)
		if w.Code != want {
			t.Errorf("origin %q: %d, want %d", origin, w.Code, want)
		}
		if want == 403 && len(w.Result().Cookies()) > 0 {
			t.Error("cookie cleared for another site")
		}
	}
	_ = http.StatusOK
}
