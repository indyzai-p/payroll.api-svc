package workspace

import (
	"testing"
	"time"
)

func TestEmptyWorkspace(t *testing.T) {
	s := Empty(time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	s.SyncOrganization("tenant", "Acme", nil)
	if err := s.Validate(); err != nil {
		t.Fatalf("empty workspace is invalid: %v", err)
	}
	if len(s.People) != 0 || s.Run.Month != "December 2026" || len(s.Organization.Units) != 2 {
		t.Fatalf("unexpected start: %d people, %s, %d units", len(s.People), s.Run.Month, len(s.Organization.Units))
	}
	actor := Actor{User: "u", Now: time.Now()}
	next, err := Apply(s, "filing.state", []byte(`{"state":"Karnataka"}`), actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range next.Filings {
		if f.Amount != 0 || f.Due[len(f.Due)-8:] != "Jan 2027" {
			t.Fatalf("filing has sample data: %+v", f)
		}
	}
	unit := s.Organization.Units[1].ID
	next, err = Apply(next, "employee.save", []byte(`{"name":"First","dept":"Ops","role":"Lead","ctc":1200000,"pan":"ABCDE1234F",`+
		`"currency":"INR","manager":"","costCenter":"HQ","bank":"12345678","ifsc":"HDFC0001234","email":"first@example.test",`+
		`"state":"Karnataka","businessUnitId":"`+unit+`"}`), actor)
	if err != nil {
		t.Fatalf("first employee: %v", err)
	}
	if p := next.employeeProfile(DefaultEmployee); p["Name"] != "First" || p["Emergency contact"] != "" {
		t.Fatalf("profile of the first employee: %v", p)
	}
	if rows, err := Read(next, "payslips", nil); err != nil || rows.(Page).Total != 0 {
		t.Fatalf("payslips before any payment: %v %v", rows, err)
	}
}
