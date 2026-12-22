package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"indyzai/payroll/internal/workspace"
)

type fakeAuth struct{}

func (fakeAuth) Session(_ context.Context, token string) (Session, error) {
	if token != "good" {
		return Session{}, ErrUnauthenticated
	}
	return Session{User: "u1", Email: "nobody@example.test", Tenants: []Tenant{{ID: "a", Name: "A", Role: "owner"}, {ID: "b", Name: "B", Role: "member"}, {ID: "c", Name: "C", Role: "hr-admin"}}}, nil
}

type memory map[string]struct {
	state    *workspace.State
	revision int64
}

func (m memory) Load(_ context.Context, tenant, _ string) (*workspace.State, int64, error) {
	row, ok := m[tenant]
	if !ok {
		row.state, row.revision = workspace.Empty(time.Now()), 1
		m[tenant] = row
	}
	return row.state.Clone(), row.revision, nil
}

func (m memory) Save(_ context.Context, tenant, _ string, revision int64, s *workspace.State) (int64, error) {
	row := m[tenant]
	if row.revision != revision {
		return 0, workspace.ErrConflict
	}
	row.state, row.revision = s, revision+1
	m[tenant] = row
	return row.revision, nil
}

func TestAPI(t *testing.T) {
	h := (&Server{
		Auth: fakeAuth{}, Store: memory{}, Roles: DefaultRoles,
		Origins: []string{"http://localhost:9401", "*.indyzai.local"}, Ping: func(context.Context) error { return nil },
	}).Handler()
	call := func(method, path, token, tenant, match, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		r.Header.Set("X-Tenant-Id", tenant)
		if match != "" {
			r.Header.Set("If-Match", match)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const base = "/v1/payroll-workspace/"
	for _, c := range []struct {
		name, method, path, token, tenant, match, body string
		status                                         int
	}{
		{"no token", "GET", "workspace", "", "a", "", "", 401},
		{"bad token", "GET", "workspace", "bad", "a", "", "", 401},
		{"no tenant", "GET", "workspace", "good", "", "", "", 400},
		{"not a member", "GET", "workspace", "good", "z", "", "", 403},
		{"plain member", "GET", "workspace", "good", "b", "", "", 403},
		{"hyphenated role", "GET", "workspace", "good", "c", "", "", 200},
		{"read", "GET", "employees?limit=2", "good", "a", "", "", 200},
		{"bad page", "GET", "employees?limit=0", "good", "a", "", "", 422},
		{"unknown record", "GET", "employees/IZ999", "good", "a", "", "", 404},
		{"command read with GET", "GET", "employee/save", "good", "a", "", "", 405},
		{"read path with POST", "POST", "employees", "good", "a", `"1"`, "{}", 405},
		{"unknown command", "POST", "nope", "good", "a", `"1"`, "{}", 404},
		{"dotted path", "POST", "payroll.advance", "good", "a", `"1"`, "{}", 404},
		{"no revision", "POST", "payroll/advance", "good", "a", "", "{}", 428},
		{"invalid", "POST", "payroll/advance", "good", "a", `"1"`, `{"x":1}`, 422},
		{"write", "POST", "payroll/advance", "good", "a", `"1"`, "{}", 200},
		{"stale", "POST", "payroll/advance", "good", "a", `"1"`, "{}", 409},
		{"reset", "POST", "workspace/reset", "good", "a", `"2"`, "{}", 200},
	} {
		w := call(c.method, base+c.path, c.token, c.tenant, c.match, c.body)
		if w.Code != c.status {
			t.Errorf("%s: status %d, want %d: %.200s", c.name, w.Code, c.status, w.Body)
		}
	}

	w := call("GET", base+"workspace", "good", "a", "", "")
	var got struct {
		TenantID string
		Revision int64
		State    struct{ Run struct{ Stage int } }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.TenantID != "a" || got.Revision != 3 || got.State.Run.Stage != 0 || w.Header().Get("ETag") != `"3"` {
		t.Errorf("after reset: %+v %v %s", got, err, w.Header().Get("ETag"))
	}
	w = call("GET", base+"tenants", "good", "", "", "")
	if body := w.Body.String(); !strings.Contains(body, `"id":"a"`) || !strings.Contains(body, `"id":"b"`) || strings.Contains(body, `"id":"z"`) {
		t.Errorf("tenants must list the user's memberships: %s", body)
	}

	for origin, want := range map[string]bool{
		"http://localhost:9401": true, "https://payroll.indyzai.local": true,
		"http://localhost:9999": false, "https://indyzai.local.evil.test": false, "https://evilindyzai.local": false,
	} {
		r := httptest.NewRequest(http.MethodOptions, base+"workspace", nil)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("Access-Control-Allow-Origin") != ""; got != want {
			t.Errorf("origin %s allowed=%v, want %v", origin, got, want)
		}
	}
}
