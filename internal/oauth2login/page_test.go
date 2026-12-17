package oauth2login

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// callbackPage calls the callback with query and returns the status and
// the page the browser gets.
func callbackPage(t *testing.T, l login, query url.Values) (int, http.Header, string) {
	t.Helper()
	codeCh, errCh := make(chan string, 1), make(chan error, 1)
	rec := httptest.NewRecorder()
	l.callback(codeCh, errCh, io.Discard).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, callbackPath+"?"+query.Encode(), nil))
	return rec.Code, rec.Header(), rec.Body.String()
}

func TestCallbackPageLoggedIn(t *testing.T) {
	l := login{server: "https://kayra.example.com", state: "s1", meta: metadata{Issuer: "https://kayra.example.com"}}
	status, h, body := callbackPage(t, l, url.Values{"state": {"s1"}, "code": {"c1"}, "iss": {"https://kayra.example.com"}})

	if status != http.StatusOK {
		t.Fatalf("status %d, want 200", status)
	}
	for _, want := range []string{"You're logged in", "https://kayra.example.com", "data:image/png;base64,", "go back to your terminal"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("Content-Security-Policy %q: the page must load nothing from elsewhere", csp)
	}
	if strings.Contains(body, "http://") || strings.Contains(body, "fonts.googleapis") {
		t.Error("the page links an outside resource")
	}
}

// The failure page shows the callback's error, which comes from the
// query: escaped, never markup.
func TestCallbackPageFailureEscaped(t *testing.T) {
	l := login{server: "https://kayra.example.com", state: "s1", meta: metadata{Issuer: "https://kayra.example.com"}}
	status, _, body := callbackPage(t, l, url.Values{"state": {"s1"}, "iss": {"https://kayra.example.com"},
		"error": {"access_denied"}, "error_description": {"<script>alert(1)</script>"}})

	if status != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", status)
	}
	if strings.Contains(body, "<script>alert(1)") {
		t.Fatal("the error description reached the page as markup")
	}
	for _, want := range []string{"Login failed", "access_denied", "&lt;script&gt;", "infrapi-cli auth login"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}
