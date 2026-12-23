package workspace

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSyncPOS(t *testing.T) {
	now := time.Now().In(Location)
	s := Empty(now)
	s.People = []Person{{ID: "IZ001", Email: "asha@example.com", Status: "Active", Currency: "INR"}}
	s.normalize()
	opened := time.Date(now.Year(), now.Month(), 1, 9, 0, 0, 0, Location)
	raw, _ := json.Marshal(map[string]any{"branches": []string{"Main Street"}, "sessions": []map[string]any{{
		"shiftId": "s1", "email": "asha@example.com", "branchName": "Main Street",
		"openedAt": opened, "closedAt": opened.Add(9 * time.Hour)}}})
	var ops POSOperations
	if err := json.Unmarshal(raw, &ops); err != nil {
		t.Fatal(err)
	}
	admin := Access{Role: AccessAdmin}
	once := s.SyncPOS(ops, admin, now)
	twice := once.SyncPOS(ops, admin, now)
	if len(twice.POS.Branches) != 1 || len(twice.POS.Shifts) != 1 || twice.POS.Shifts[0].Overtime != 1 {
		t.Fatalf("branches %+v shifts %+v", twice.POS.Branches, twice.POS.Shifts)
	}
	if outside := s.SyncPOS(ops, Access{Role: AccessHR}, now); len(outside.POS.Shifts) != 0 {
		t.Fatal("attendance outside the caller's scope was added")
	}
}
