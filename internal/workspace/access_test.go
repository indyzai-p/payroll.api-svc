package workspace

import (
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
