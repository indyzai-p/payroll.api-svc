package workspace

import (
	"encoding/json"
	"time"
)

// POSOperations is one month of stores and counter sessions, as pos.api-svc (GET /api/v1/hr/operations)
// reports them: change both together.
type POSOperations struct {
	Branches []string `json:"branches"`
	Sessions []struct {
		ShiftID    string    `json:"shiftId"`
		POSStaffID string    `json:"posStaffId"`
		Email      string    `json:"email"`
		Name       string    `json:"name"`
		Branch     string    `json:"branchName"`
		OpenedAt   time.Time `json:"openedAt"`
		ClosedAt   time.Time `json:"closedAt"`
	} `json:"sessions"`
}

// SyncPOS adds what POS holds for the payroll month: its stores, and attendance from its counter
// sessions. Sessions go through the inbox like the ones POS publishes, so nothing is counted twice.
// A non-administrator adds only the attendance of employees in their scope.
func (s *State) SyncPOS(ops POSOperations, a Access, now time.Time) *State {
	next := s.Clone()
	for _, name := range ops.Branches {
		if a.Role == AccessAdmin {
			next.storeFor("", name) //nolint:errcheck // an unusable name only leaves that store out
		}
	}
	scope := next.scope(a)
	month, _ := periodStart(next.Run.Month)
	for _, v := range ops.Sessions {
		if v.OpenedAt.In(Location).Format("2006-01") != month.Format("2006-01") {
			continue
		}
		p := next.find(source{ExternalID: v.POSStaffID, Email: v.Email})
		if a.Role != AccessAdmin && (p == nil || !scope[p.ID]) {
			continue
		}
		data, err := json.Marshal(map[string]any{"shiftId": v.ShiftID, "posStaffId": v.POSStaffID, "email": v.Email,
			"name": v.Name, "branchName": v.Branch, "openedAt": v.OpenedAt, "closedAt": v.ClosedAt})
		if err != nil || hasShift(next, "POS-"+v.ShiftID) {
			continue
		}
		// A full inbox leaves the rest for the next sync.
		if received, err := next.Receive(Event{ID: "sync-" + v.ShiftID, Type: AttendanceRecorded, TenantID: "", Data: data}, now); err == nil && received != nil {
			next = received
		}
	}
	return next
}

func hasShift(s *State, id string) bool {
	for _, r := range s.POS.Shifts {
		if r.ID == id {
			return true
		}
	}
	return false
}

// Month is the payroll month as YYYY-MM.
func (s *State) Month() (string, bool) {
	start, ok := periodStart(s.Run.Month)
	return start.Format("2006-01"), ok
}
