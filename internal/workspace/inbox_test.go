package workspace

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func event(id, kind string, data map[string]any) Event {
	raw, _ := json.Marshal(data)
	return Event{ID: id, Type: kind, Version: 1, TenantID: "t1", Data: raw}
}

func TestEventsFromPOS(t *testing.T) {
	ctx := context.Background()
	q := &memory{s: Empty(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))}
	deliver := func(ev Event) *State {
		t.Helper()
		if err := Deliver(ctx, q, ev); err != nil {
			t.Fatal(err)
		}
		return q.s
	}
	who := func(extra map[string]any) map[string]any {
		m := map[string]any{"email": "asha@example.com", "posStaffId": "sub-1", "name": "Asha", "by": "boss@example.com"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	shift := map[string]any{"shiftId": "s1", "branchCode": "central", "branchName": "Central",
		"openedAt": "2026-12-02T03:30:00Z", "closedAt": "2026-12-02T13:30:00Z"}

	// Attendance of someone who is not in payroll yet waits for them.
	s := deliver(event("e1", AttendanceRecorded, who(shift)))
	if len(s.Inbox) != 1 || s.Inbox[0].Status != "waiting" || len(s.POS.Shifts) != 0 {
		t.Fatalf("unmatched attendance: %+v", s.Inbox)
	}
	hired := event("e2", EmployeeCreated, who(map[string]any{"role": "Cashier", "ctc": 360000, "currency": "INR", "state": "Karnataka", "joined": "2026-12-01"}))
	deliver(hired)
	s = deliver(hired) // redelivered
	// The waiting shift applies on the next pass, which the new employee triggers.
	if err := ProcessQueued(ctx, q, map[string]int64{}); err != nil {
		t.Fatal(err)
	}
	s = q.s
	if len(s.People) != 1 || s.People[0].POSStaffID != "sub-1" || len(s.Inbox) != 0 {
		t.Fatalf("people %+v inbox %+v", s.People, s.Inbox)
	}
	if len(s.POS.Shifts) != 1 || s.POS.Shifts[0].Hours != 8 || s.POS.Shifts[0].Overtime != 2 || !s.POS.Shifts[0].Approved {
		t.Fatalf("shift %+v", s.POS.Shifts)
	}
	// The clock entry for the same hours adds nothing.
	s = deliver(event("e2b", AttendanceRecorded, who(map[string]any{"shiftId": "att-1", "branchName": "Central",
		"openedAt": "2026-12-02T04:00:00Z", "closedAt": "2026-12-02T13:00:00Z"})))
	if len(s.POS.Shifts) != 1 {
		t.Fatalf("overlap counted twice: %+v", s.POS.Shifts)
	}
	before, _ := s.cyclePay(s.People[0])

	s = deliver(event("e3", LeaveRecorded, who(map[string]any{"from": "2026-12-07", "to": "2026-12-08", "leaveType": Unpaid})))
	s = deliver(event("e4", PayRecorded, who(map[string]any{"kind": "commission", "amount": 500, "date": "2026-12-10"})))
	s = deliver(event("e5", PayRecorded, who(map[string]any{"kind": "bonus", "amount": 900, "date": "2027-01-05"})))
	s = deliver(event("e6", PayRecorded, map[string]any{"email": "asha@example.com", "by": "sub-1", "kind": "bonus", "amount": 900, "date": "2026-12-10"}))
	after, _ := s.cyclePay(s.People[0])
	want := before.Gross - 360000/12.0*2/30 + 500
	if diff := after.Gross - want; diff > 0.01 || diff < -0.01 {
		t.Fatalf("gross %v, want %v", after.Gross, want)
	}
	if len(s.Inbox) != 2 || s.Inbox[0].Status != "waiting" || s.Inbox[1].Status != "rejected" {
		t.Fatalf("inbox %+v", s.Inbox)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	view := s.WithRules()
	if view.Inbox[0].Data != nil || view.Received != nil || s.Inbox[0].Data == nil {
		t.Fatal("event data must stay on the server")
	}
	if Deliver(ctx, q, Event{ID: "x", Type: PayRecorded}) == nil {
		t.Fatal("an event without an organization is refused")
	}
}
