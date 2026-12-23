package workspace

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var readPaths = []string{
	"pos/branches", "pos/shifts", "workspace", "employees", "requests", "payroll/current", "payroll/runs",
	"profile", "tax/declarations", "filings", "settings", "integrations", "notifications", "audit",
	"organization", "organization/hierarchy", "reports/payroll", "backup", "leave/balances", "payslips", "catalog",
}

// Page is a slice of a collection.
type Page struct {
	Items  any `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func page[T any](rows []T, q url.Values) (Page, error) {
	read := func(key string, fallback, min, max int) (int, error) {
		if !q.Has(key) {
			return fallback, nil
		}
		n, err := strconv.Atoi(q.Get(key))
		if err != nil || n < min || n > max {
			return 0, invalid("Invalid pagination.")
		}
		return n, nil
	}
	limit, err := read("limit", 100, 1, 1000)
	if err != nil {
		return Page{}, err
	}
	offset, err := read("offset", 0, 0, 1<<31-1)
	if err != nil {
		return Page{}, err
	}
	start := min(offset, len(rows))
	return Page{Items: list(rows[start:min(start+limit, len(rows))]), Total: len(rows), Limit: limit, Offset: offset}, nil
}

func filter[T any](rows []T, keep func(T) bool) []T {
	out := []T{}
	for _, r := range rows {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

// matches reports whether value passes the optional query filter key.
func matches(q url.Values, key, value string) bool { return !q.Has(key) || q.Get(key) == value }

type line struct {
	EmployeeID string `json:"employeeId"`
	Name       string `json:"name,omitempty"`
	Dept       string `json:"dept,omitempty"`
	CostCenter string `json:"costCenter,omitempty"`
	Currency   string `json:"currency"`
	Amounts
}

// Read answers GET <path> from the state.
func Read(s *State, path string, q url.Values) (any, error) {
	personal := DefaultEmployee
	if q.Has("employeeId") {
		personal = q.Get("employeeId")
	}
	if slices.Contains([]string{"profile", "tax/declarations", "leave/balances", "payslips"}, path) && s.person(personal) == nil {
		return nil, notFound("Employee not found.")
	}
	switch path {
	case "organization/hierarchy":
		return s.Organization, nil
	case "pos/branches":
		return page(s.POS.Branches, q)
	case "pos/shifts":
		return page(filter(s.POS.Shifts, func(r Shift) bool { return matches(q, "branchId", r.BranchID) }), q)
	case "catalog":
		reads, posts := []string{}, map[string]string{}
		for _, p := range readPaths {
			reads = append(reads, BasePath+"/"+p)
		}
		for _, name := range CommandNames() {
			posts[name] = BasePath + "/" + strings.ReplaceAll(name, ".", "/")
		}
		return map[string]any{"simulation": true, "reads": reads, "commands": posts}, nil
	case "workspace", "backup":
		return s, nil
	case "employees":
		term := strings.ToLower(q.Get("q"))
		return page(filter(s.People, func(p Person) bool {
			return (term == "" || strings.Contains(strings.ToLower(p.Name+" "+p.ID+" "+p.Email), term)) &&
				matches(q, "branchId", p.BranchID) && matches(q, "businessUnitId", p.BusinessUnitID) &&
				matches(q, "status", p.Status) && matches(q, "dept", p.Dept)
		}), q)
	case "requests":
		return page(filter(s.Requests, func(r Request) bool {
			return matches(q, "employeeId", r.EmployeeID) && matches(q, "kind", r.Kind) && matches(q, "status", r.Status)
		}), q)
	case "payroll/current":
		results := []line{}
		for _, p := range s.cyclePeople() {
			a, _ := s.cyclePay(p)
			results = append(results, line{EmployeeID: p.ID, Currency: p.Currency, Amounts: a})
		}
		return struct {
			Run
			Results []line `json:"results"`
		}{s.Run, results}, nil
	case "payroll/runs":
		return page(s.Runs, q)
	case "profile":
		return s.employeeProfile(personal), nil
	case "tax/declarations":
		if d, ok := s.EmployeeDeclarations[personal]; ok {
			return d, nil
		}
		if personal == DefaultEmployee {
			return s.Declarations, nil
		}
		empty := map[string]Declaration{}
		for key := range s.Declarations {
			empty[key] = Declaration{}
		}
		return empty, nil
	case "filings":
		return page(filter(s.Filings, func(f Filing) bool { return matches(q, "state", f.State) }), q)
	case "settings":
		return s.Settings, nil
	case "integrations":
		return page(s.Integrations, q)
	case "notifications":
		return page(s.Notifications, q)
	case "audit":
		return page(s.Audit, q)
	case "organization":
		rows := []map[string]string{}
		for _, p := range s.People {
			rows = append(rows, map[string]string{"id": p.ID, "name": p.Name, "role": p.Role, "manager": p.Manager,
				"dept": p.Dept, "costCenter": p.CostCenter, "status": p.Status})
		}
		return page(rows, q)
	case "leave/balances":
		items := []map[string]any{}
		for _, kind := range []string{"Annual", "Sick", "Casual"} {
			items = append(items, map[string]any{"type": kind, "available": s.leaveBalance(kind, personal, s.leaveYear(""))})
		}
		return map[string]any{"employeeId": personal, "items": items}, nil
	case "payslips":
		months := []string{}
		for _, r := range s.Runs {
			months = append(months, r.Month)
		}
		rows := []map[string]any{}
		for _, month := range months {
			if a, ok := s.payslip(month, personal); ok && matches(q, "month", month) {
				rows = append(rows, map[string]any{"month": month, "employeeId": personal, "amounts": a, "simulation": true})
			}
		}
		return page(rows, q)
	case "reports/payroll":
		return report(s, q)
	}
	if kind, id, ok := strings.Cut(path, "/"); ok && id != "" && !strings.Contains(id, "/") {
		switch kind {
		case "employees":
			if p := s.person(id); p != nil {
				return p, nil
			}
			return nil, notFound("Record not found.")
		case "requests":
			if i := slices.IndexFunc(s.Requests, func(r Request) bool { return r.ID == id }); i >= 0 {
				return s.Requests[i], nil
			}
			return nil, notFound("Record not found.")
		}
	}
	if _, ok := commands[strings.ReplaceAll(path, "/", ".")]; ok {
		return nil, &Error{http.StatusMethodNotAllowed, "Endpoint not available for this method."}
	}
	return nil, notFound("Endpoint not available for this method.")
}

// IsReadPath reports whether path is served by GET only.
func IsReadPath(path string) bool { return slices.Contains(readPaths, path) }

func report(s *State, q url.Values) (any, error) {
	currency := "INR"
	if q.Has("currency") {
		currency = q.Get("currency")
	}
	if !slices.Contains(currencies, currency) {
		return nil, invalid("Unsupported currency.")
	}
	items := []line{}
	gross, net := 0.0, 0.0
	for _, p := range s.cyclePeople() {
		if p.Currency != currency || !matches(q, "dept", p.Dept) || !matches(q, "branchId", p.BranchID) {
			continue
		}
		a, _ := s.cyclePay(p)
		items = append(items, line{EmployeeID: p.ID, Name: p.Name, Dept: p.Dept, CostCenter: p.CostCenter, Currency: currency, Amounts: a})
		gross, net = gross+a.Gross, net+a.Net
	}
	rows, err := page(items, q)
	if err != nil {
		return nil, err
	}
	return struct {
		Month      string  `json:"month"`
		Currency   string  `json:"currency"`
		Simulation bool    `json:"simulation"`
		Gross      float64 `json:"gross"`
		Net        float64 `json:"net"`
		Page
	}{s.Run.Month, currency, true, gross, net, rows}, nil
}

// BasePath is where the workspace API is served.
const BasePath = "/v1/payroll-workspace"
