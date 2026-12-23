package workspace

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestAccess(t *testing.T) {
	nodes := []Node{
		{ID: "n-us", Name: "US", Code: "US-1", MyRole: ""},
		{ID: "n-in", Name: "India", Code: "IN", MyRole: "manager"},
		{ID: "n-team", ParentID: "n-in", Name: "Team", MyRole: "manager"},
	}
	s := Seed()
	s.SyncOrganization("tenant", "Acme", nodes)
	if err := s.Validate(); err != nil {
		t.Fatalf("synced workspace is invalid: %v", err)
	}
	// Two employees move into auth units; IZ001 stays in a workspace unit the manager does not hold.
	var inside, outside string
	for i := range s.People {
		p := &s.People[i]
		if p.ID == DefaultEmployee || p.Currency != "INR" {
			continue
		}
		if inside == "" {
			p.BusinessUnitID, inside = "n-team", p.ID
		} else if outside == "" {
			outside = p.ID
		}
	}
	email := func(id string) string { return s.person(id).Email }

	hr, ok := s.ResolveAccess(false, email(DefaultEmployee), nodes)
	if !ok || hr.Role != AccessHR || hr.EmployeeID != DefaultEmployee {
		t.Fatalf("manager access: %+v %v", hr, ok)
	}
	view := s.Project(hr, "u1")
	if view.person(inside) == nil || view.person(DefaultEmployee) == nil || view.person(outside) != nil {
		t.Fatal("manager sees the wrong employees")
	}
	if len(view.Filings) != 0 || view.Validate() != nil {
		t.Fatalf("manager view: %d filings, %v", len(view.Filings), view.Validate())
	}

	self, ok := s.ResolveAccess(false, email(inside), nil)
	if !ok || self.Role != AccessEmployee {
		t.Fatalf("employee access: %+v", self)
	}
	if got := s.Project(self, "u2"); len(got.People) != 1 || got.Profile["Bank account"] != "" || !complete(got.Profile) {
		t.Fatalf("employee sees %d people", len(got.People))
	}
	if _, ok := s.ResolveAccess(false, "nobody@example.test", nil); ok {
		t.Fatal("a member without a record or unit got access")
	}

	run := func(a Access, name, body, employee string) error {
		if err := a.Permit(name); err != nil {
			return err
		}
		next, err := Apply(s, name, []byte(body), Actor{User: "u", Employee: employee, Now: time.Now()})
		if err != nil {
			return err
		}
		return Guard(a, name, s, next)
	}
	ticket := func(id string) string { return `{"kind":"Support","title":"Help","employeeId":"` + id + `"}` }
	if err := run(self, "request.submit", ticket(inside), inside); err != nil {
		t.Fatalf("own request: %v", err)
	}
	for name, err := range map[string]error{
		"request for someone else":       run(self, "request.submit", ticket(outside), inside),
		"same, other key case":           run(self, "request.submit", `{"kind":"Support","title":"Help","EmployeeID":"`+outside+`"}`, inside),
		"employee runs HR command":       run(self, "employee.exit", `{"id":"`+inside+`"}`, inside),
		"manager outside their units":    run(hr, "employee.exit", `{"id":"`+outside+`","date":"2026-08-31","reason":"x"}`, DefaultEmployee),
		"manager asks for another":       run(hr, "request.submit", ticket(outside), DefaultEmployee),
		"manager changes tenant setting": run(hr, "settings.save", `{}`, DefaultEmployee),
		"own salary change":              run(self, "request.submit", `{"kind":"Salary Change","title":"Raise","newCtc":9999999,"employeeId":"`+inside+`"}`, inside),
	} {
		if err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
}

func TestMaskingAndOwnPay(t *testing.T) {
	nodes := []Node{{ID: "n-in", Name: "India", Code: "IN", MyRole: "manager"}}
	s := Seed()
	s.SyncOrganization("tenant", "Acme", nodes)
	var other string
	for i := range s.People {
		if p := &s.People[i]; p.Currency == "INR" {
			p.BusinessUnitID = "n-in"
			if p.ID != DefaultEmployee {
				other = p.ID
			}
		}
	}
	hr, ok := s.ResolveAccess(false, s.person(DefaultEmployee).Email, nodes)
	if !ok || hr.Role != AccessHR {
		t.Fatalf("access: %+v %v", hr, ok)
	}

	view := s.Project(hr, "u")
	stored, shown := *s.person(other), *view.person(other)
	if shown.PAN != mask(stored.PAN) || shown.Bank != mask(stored.Bank) || shown.PAN == stored.PAN || shown.Bank == stored.Bank {
		t.Fatalf("other people's identifiers are not masked: %q %q", shown.PAN, shown.Bank)
	}
	if view.person(DefaultEmployee).PAN != s.person(DefaultEmployee).PAN {
		t.Fatal("own identifiers were masked")
	}

	run := func(name, body string) (*State, error) {
		next, err := Apply(s, name, s.Unmask(name, []byte(body)), Actor{User: "u", Employee: DefaultEmployee, Now: time.Now()})
		if err == nil {
			err = Guard(hr, name, s, next)
		}
		return next, err
	}
	save := func(p Person) string {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	shown.Manager = stored.Manager
	shown.Dept = "Changed"
	next, err := run("employee.save", save(shown))
	if err != nil {
		t.Fatalf("saving a masked record: %v", err)
	}
	if got := next.person(other); got.PAN != stored.PAN || got.Bank != stored.Bank || got.Dept != "Changed" {
		t.Fatalf("masked save stored %q %q", got.PAN, got.Bank)
	}

	own := *s.person(DefaultEmployee)
	own.CTC *= 2
	for name, err := range map[string]error{
		"own salary": func() error { _, err := run("employee.save", save(own)); return err }(),
		"own bonus": func() error {
			_, err := run("payroll.adjust", `{"id":"`+DefaultEmployee+`","values":{"bonus":1000}}`)
			return err
		}(),
	} {
		var e *Error
		if !errors.As(err, &e) || e.Status != 403 {
			t.Errorf("%s: %v", name, err)
		}
	}

	s.Requests = append(s.Requests, Request{ID: "EX-own", EmployeeID: DefaultEmployee, Kind: "Expense", Title: "Taxi", Amount: 10, Status: "Pending", History: []string{}})
	if _, err := run("request.decide", `{"id":"EX-own"}`); err == nil {
		t.Error("approving an own expense was allowed")
	}
}
