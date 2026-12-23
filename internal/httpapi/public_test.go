package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"indyzai/payroll/internal/workspace"
)

// The calculator's rules need no token; everything else on the workspace path still does.
func TestPublicRulesNeedNoSignIn(t *testing.T) {
	handler := (&Server{}).Handler()
	get := func(path string) int {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, workspace.BasePath+path, nil))
		return w.Code
	}
	want := http.StatusOK
	if workspace.DefaultRules() == nil {
		want = http.StatusServiceUnavailable
	}
	if got := get("/public/rules"); got != want {
		t.Errorf("public rules: status %d, want %d", got, want)
	}
	if got := get("/tenants"); got != http.StatusUnauthorized {
		t.Errorf("tenants without a token: status %d", got)
	}
}
