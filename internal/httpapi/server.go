// Package httpapi serves the payroll workspace API (docs/API.md).
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"indyzai/payroll/internal/platform/accesslog"
	"indyzai/payroll/internal/workspace"
)

const (
	maxBody      = 4 << 20
	tenantHeader = "X-Tenant-Id"
)

// Server holds what the handlers need.
type Server struct {
	Auth  Authenticator
	Store workspace.Store
	// Directory supplies the organization tree; without one only tenant roles grant access.
	Directory Directory
	// Roles are the tenant roles with administrator access.
	Roles []string
	// Origins are the browser origins allowed to call the API: exact ("http://localhost:9401") or a
	// subdomain wildcard ("*.indyzai.local").
	Origins []string
	Ping    func(context.Context) error
	// POS, when set, limits POS features to organizations that have the app.
	POS POS
	// Async leaves disbursements to the payroll worker.
	Async bool
}

// Handler returns the routes with CORS and response headers applied.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc(workspace.BasePath+"/", s.workspace)
	// No sign-in: the landing page calculator needs the default rules and nothing about any organization.
	mux.HandleFunc("GET "+workspace.BasePath+"/public/rules", s.publicRules)
	return s.headers(accesslog.Routes(mux))
}

func (s *Server) publicRules(w http.ResponseWriter, _ *http.Request) {
	rules := workspace.DefaultRules()
	if rules == nil {
		fail(w, http.StatusServiceUnavailable, "The payroll rules are not loaded.")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	reply(w, http.StatusOK, rules)
}

func (s *Server) originAllowed(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return slices.ContainsFunc(s.Origins, func(o string) bool {
		if suffix, ok := strings.CutPrefix(o, "*"); ok && strings.HasPrefix(suffix, ".") {
			return strings.HasSuffix(u.Hostname(), suffix)
		}
		return o == origin
	})
}

func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" && s.originAllowed(origin) {
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Expose-Headers", "ETag")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match, "+tenantHeader)
				h.Set("Access-Control-Max-Age", "600")
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.Ping(ctx); err != nil {
		slog.Warn("health check", "error", err)
		reply(w, http.StatusServiceUnavailable, map[string]string{"status": "database unavailable"})
		return
	}
	reply(w, http.StatusOK, map[string]string{"status": "ok"})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body) //nolint:errcheck // the client has gone
}

func fail(w http.ResponseWriter, status int, detail string) {
	reply(w, status, map[string]string{"detail": detail})
}

// problem reports a domain error to the caller; anything else is logged and hidden.
func problem(w http.ResponseWriter, r *http.Request, err error) {
	var e *workspace.Error
	if errors.As(err, &e) {
		fail(w, e.Status, e.Message)
		return
	}
	slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	fail(w, http.StatusServiceUnavailable, "The payroll service is temporarily unavailable.")
}

type envelope struct {
	SchemaVersion int              `json:"schemaVersion"`
	TenantID      string           `json:"tenantId"`
	Revision      int64            `json:"revision"`
	Simulation    bool             `json:"simulation"`
	Data          any              `json:"data"`
	State         *workspace.State `json:"state"`
	Access        workspace.Access `json:"access"`
}

// caller is the signed-in user acting on one organization.
type caller struct {
	Session
	tenant Tenant
	nodes  []workspace.Node
	token  string
}

// load returns the tenant's workspace with the auth tree applied, and what the caller may do in it.
func (s *Server) load(ctx context.Context, c caller) (*workspace.State, int64, workspace.Access, error) {
	state, revision, err := s.Store.Load(ctx, c.tenant.ID, c.User)
	if err != nil {
		return nil, 0, workspace.Access{}, err
	}
	state.SyncOrganization(c.tenant.ID, c.tenant.Name, c.nodes)
	access, ok := state.ResolveAccess(allowed(c.tenant, s.Roles), c.Email, c.nodes)
	if !ok {
		return nil, 0, access, &workspace.Error{Status: http.StatusForbidden,
			Message: "You do not have payroll access to this organization. Ask an administrator to add you as an employee or give you a unit to manage."}
	}
	access.POS = s.POS == nil
	if s.POS != nil {
		// Without an answer POS features stay off; the rest of payroll still works.
		if access.POS, err = s.POS.Enabled(ctx, c.token, c.tenant.ID); err != nil {
			slog.Warn("POS access", "error", err)
		}
	}
	return state, revision, access, nil
}

func send(w http.ResponseWriter, c caller, revision int64, data any, state *workspace.State, access workspace.Access) {
	w.Header().Set("ETag", `"`+strconv.FormatInt(revision, 10)+`"`)
	reply(w, http.StatusOK, envelope{workspace.SchemaVersion, c.tenant.ID, revision, true, data, state, access})
}

func (s *Server) workspace(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, workspace.BasePath+"/")
	// The mux only matches the prefix; name known operations for the access log. Anything else stays
	// under the prefix, so a made-up path is never logged.
	if path == "tenants" || workspace.IsReadPath(path) || slices.Contains(workspace.CommandNames(), strings.ReplaceAll(path, "/", ".")) {
		r.Pattern = workspace.BasePath + "/" + path
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "Method not allowed.")
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || strings.TrimSpace(token) == "" {
		fail(w, http.StatusUnauthorized, "Bearer token required.")
		return
	}
	session, err := s.Auth.Session(r.Context(), strings.TrimSpace(token))
	if errors.Is(err, ErrUnauthenticated) {
		fail(w, http.StatusUnauthorized, "Invalid or expired access token.")
		return
	}
	if err != nil {
		slog.Error("auth service", "error", err)
		fail(w, http.StatusServiceUnavailable, "The auth service is unavailable.")
		return
	}
	// Organizations are listed before one is selected, so this needs no tenant.
	if path == "tenants" && r.Method == http.MethodGet {
		// Every membership: access within one is decided when it is opened.
		items := append([]Tenant{}, session.Tenants...)
		reply(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	tenant := strings.TrimSpace(r.Header.Get(tenantHeader))
	if tenant == "" || len(tenant) > 80 {
		fail(w, http.StatusBadRequest, tenantHeader+" is required.")
		return
	}
	i := slices.IndexFunc(session.Tenants, func(t Tenant) bool { return t.ID == tenant })
	if i < 0 {
		fail(w, http.StatusForbidden, "You are not a member of this organization.")
		return
	}
	c := caller{Session: session, tenant: session.Tenants[i], token: strings.TrimSpace(token)}
	if s.Directory != nil {
		c.nodes, err = s.Directory.Tree(r.Context(), strings.TrimSpace(token), tenant)
		if errors.Is(err, ErrUnauthenticated) {
			fail(w, http.StatusUnauthorized, "Invalid or expired access token.")
			return
		}
		if err != nil {
			slog.Error("auth service", "error", err)
			fail(w, http.StatusServiceUnavailable, "The auth service is unavailable.")
			return
		}
	}
	if r.Method == http.MethodGet {
		s.read(w, r, c, path)
		return
	}
	s.write(w, r, c, path)
}

func (s *Server) read(w http.ResponseWriter, r *http.Request, c caller, path string) {
	state, revision, access, err := s.load(r.Context(), c)
	if err != nil {
		problem(w, r, err)
		return
	}
	query := r.URL.Query()
	// Personal reads are about the signed-in employee. Administrators without a record keep the default.
	if (access.Role != workspace.AccessAdmin || access.EmployeeID != "") && !query.Has("employeeId") && slices.Contains([]string{"profile", "tax/declarations", "leave/balances", "payslips"}, path) {
		query.Set("employeeId", access.EmployeeID)
	}
	state = state.Project(access, c.User).WithRules()
	data, err := workspace.Read(state, path, query)
	if err != nil {
		problem(w, r, err)
		return
	}
	send(w, c, revision, data, state, access)
}

func (s *Server) write(w http.ResponseWriter, r *http.Request, c caller, path string) {
	name := strings.ReplaceAll(path, "/", ".")
	reset := name == "workspace.reset"
	sync := name == "pos.sync"
	if !reset && !sync && !slices.Contains(workspace.CommandNames(), name) || strings.Contains(path, ".") {
		if workspace.IsReadPath(path) {
			fail(w, http.StatusMethodNotAllowed, "Endpoint not available for this method.")
		} else {
			fail(w, http.StatusNotFound, "Unknown operation.")
		}
		return
	}
	match := r.Header.Get("If-Match")
	if match == "" {
		fail(w, http.StatusPreconditionRequired, "If-Match with the workspace revision is required.")
		return
	}
	expected, err := strconv.ParseInt(strings.Trim(match, `"`), 10, 64)
	if err != nil {
		fail(w, http.StatusBadRequest, "If-Match must be the workspace revision.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "Request body is too large.")
		return
	}
	state, revision, access, err := s.load(r.Context(), c)
	if err != nil {
		problem(w, r, err)
		return
	}
	if err := access.Permit(name); err != nil {
		problem(w, r, err)
		return
	}
	if strings.HasPrefix(name, "pos.") && !access.POS {
		fail(w, http.StatusForbidden, "This organization does not have the POS app.")
		return
	}
	if revision != expected {
		problem(w, r, workspace.ErrConflict)
		return
	}
	employee := r.URL.Query().Get("employeeId")
	if (access.Role != workspace.AccessAdmin || access.EmployeeID != "") && employee == "" {
		// Never the sample employee the engine would assume.
		if employee = access.EmployeeID; employee == "" {
			employee = "-"
		}
	}
	actor := workspace.Actor{User: c.User, Employee: employee, Now: time.Now()}
	var next *workspace.State
	if reset {
		next = workspace.Empty(time.Now())
		next.SyncOrganization(c.tenant.ID, c.tenant.Name, c.nodes)
	} else if sync {
		if s.POS == nil {
			fail(w, http.StatusServiceUnavailable, "POS is not connected.")
			return
		}
		month, ok := state.Month()
		if !ok {
			fail(w, http.StatusConflict, "The payroll month is not set.")
			return
		}
		ops, err := s.POS.Operations(r.Context(), c.token, c.tenant.ID, month)
		if err != nil {
			problem(w, r, err)
			return
		}
		next = state.SyncPOS(ops, access, actor.Now)
	} else {
		if access.Role != workspace.AccessAdmin {
			body = state.Unmask(name, body)
		}
		next, err = workspace.Apply(state, name, body, actor)
		if err == nil {
			err = workspace.Guard(access, name, state, next)
		}
		if err != nil {
			problem(w, r, err)
			return
		}
		// The disbursement was accepted: hand it to the worker.
		if s.Async && next.Run.Paid && !state.Run.Paid {
			next = state.QueuePayroll(actor)
		}
	}
	revision, err = s.Store.Save(r.Context(), c.tenant.ID, c.User, revision, next)
	if err != nil {
		problem(w, r, err)
		return
	}
	send(w, c, revision, map[string]any{"simulation": true, "message": "Operation completed"}, next.Project(access, c.User).WithRules(), access)
}
