package workspace

import (
	"encoding/json"
	"slices"
	"strings"
)

var errPOSLocked = invalid("POS inputs are locked. Start a new payroll cycle before making changes.")

func (s *State) branch(id string) *Branch {
	for i := range s.POS.Branches {
		if s.POS.Branches[i].ID == id {
			return &s.POS.Branches[i]
		}
	}
	return nil
}

func branchSave(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		ID             string `json:"id"`
		Name           string `json:"name"`
		Code           string `json:"code"`
		Active         *bool  `json:"active"`
		BusinessUnitID string `json:"businessUnitId"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	p.ID, p.Name, p.Code, p.BusinessUnitID = strings.TrimSpace(p.ID), strings.TrimSpace(p.Name), strings.TrimSpace(p.Code), strings.TrimSpace(p.BusinessUnitID)
	if s.locked() {
		return "", errPOSLocked
	}
	if p.Name == "" || !codeRE.MatchString(p.Code) {
		return "", invalid("Enter a store name and a 2–16 character uppercase code.")
	}
	if slices.ContainsFunc(s.POS.Branches, func(b Branch) bool { return b.Code == p.Code && b.ID != p.ID }) {
		return "", invalid("Store code is already in use.")
	}
	if p.ID == "" {
		s.POS.Branches = append(s.POS.Branches, Branch{ID: uuid(), Name: p.Name, Code: p.Code, Active: true, BusinessUnitID: p.BusinessUnitID})
		return "", nil
	}
	b := s.branch(p.ID)
	if b == nil {
		return "", notFound("Store not found.")
	}
	if p.Active != nil && !*p.Active && slices.ContainsFunc(s.People, func(e Person) bool { return e.BranchID == p.ID && e.Status != "Exited" }) {
		return "", invalid("Reassign active employees before archiving a store.")
	}
	b.Name, b.Code = p.Name, p.Code
	if p.Active != nil {
		b.Active = *p.Active
	}
	if p.BusinessUnitID != "" {
		b.BusinessUnitID = p.BusinessUnitID
	}
	return p.ID, nil
}

func employeeAssign(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		ID         string `json:"id"`
		BranchID   string `json:"branchId"`
		POSStaffID string `json:"posStaffId"`
	}
	if err := decode(payload, &p, "branchId", "posStaffId"); err != nil {
		return "", err
	}
	if err := text("id", &p.ID); err != nil {
		return "", err
	}
	if s.locked() {
		return "", errPOSLocked
	}
	person := s.person(p.ID)
	if person == nil || person.Status == "Exited" {
		return "", invalid("Active employee not found.")
	}
	if b := s.branch(p.BranchID); p.BranchID != "" && (b == nil || !b.Active) {
		return "", invalid("Active store not found.")
	}
	staff := strings.TrimSpace(p.POSStaffID)
	if staff != "" && slices.ContainsFunc(s.People, func(e Person) bool { return e.ID != p.ID && e.POSStaffID == staff }) {
		return "", invalid("POS staff ID is already linked.")
	}
	person.BranchID, person.POSStaffID = p.BranchID, staff
	return p.ID, nil
}

func shiftsImport(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		Rows []json.RawMessage `json:"rows"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	if s.locked() {
		return "", errPOSLocked
	}
	if len(p.Rows) < 1 || len(p.Rows) > 1000 {
		return "", invalid("Import 1–1000 shifts at a time.")
	}
	ids := map[string]bool{}
	for _, raw := range p.Rows {
		var row struct {
			ID         string  `json:"id"`
			EmployeeID string  `json:"employeeId"`
			BranchID   string  `json:"branchId"`
			Date       string  `json:"date"`
			Hours      float64 `json:"hours"`
			Overtime   float64 `json:"overtime"`
		}
		if err := decode(raw, &row, "id", "employeeId", "branchId", "date", "hours", "overtime"); err != nil {
			return "", err
		}
		row.ID = strings.TrimSpace(row.ID)
		if row.ID == "" || ids[row.ID] {
			return "", invalid("Shift IDs must be unique within the import.")
		}
		ids[row.ID] = true
		person := s.person(row.EmployeeID)
		branch := s.branch(row.BranchID)
		if person == nil || person.Status == "Exited" || person.BranchID != row.BranchID || branch == nil || !branch.Active {
			return "", invalid("Each shift must match an employee assigned to an active store.")
		}
		if !shiftPeriod(row.Date, s.Run.Month) {
			return "", invalid("Shift dates must be valid dates in the current payroll month.")
		}
		if row.Hours < 0 || row.Hours > 24 || row.Overtime < 0 || row.Overtime > 24 || row.Hours+row.Overtime > 24 {
			return "", invalid("Regular and overtime hours combined cannot exceed 24 hours per shift.")
		}
		if slices.ContainsFunc(s.Requests, func(r Request) bool {
			return r.EmployeeID == row.EmployeeID && r.Kind == "Exit settlement" && open(r)
		}) {
			return "", invalid("Final settlement inputs are fixed; no new attendance can be imported for this employee.")
		}
		shift := Shift{ID: row.ID, EmployeeID: row.EmployeeID, BranchID: row.BranchID, Date: row.Date, Hours: row.Hours, Overtime: row.Overtime}
		i := slices.IndexFunc(s.POS.Shifts, func(o Shift) bool { return o.ID == row.ID })
		if i < 0 {
			s.POS.Shifts = append(s.POS.Shifts, shift)
			continue
		}
		// An identical reimport keeps the approval; different values are rejected.
		shift.Approved = s.POS.Shifts[i].Approved
		if shift != s.POS.Shifts[i] {
			return "", invalid("An existing shift ID cannot be overwritten.")
		}
	}
	byDay := map[string]float64{}
	for _, r := range s.POS.Shifts {
		key := r.EmployeeID + ":" + r.Date
		if byDay[key] += r.Hours + r.Overtime; byDay[key] > 24 {
			return "", invalid("Combined employee hours cannot exceed 24 in one day.")
		}
	}
	return "", nil
}

func shiftIDs(s *State, payload []byte, empty string) ([]string, error) {
	var p struct {
		IDs []string `json:"ids"`
	}
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if s.locked() {
		return nil, errPOSLocked
	}
	if len(p.IDs) < 1 || len(p.IDs) > 1000 {
		return nil, invalid(empty)
	}
	return p.IDs, nil
}

func shiftsRemove(s *State, payload []byte, _ Actor) (string, error) {
	ids, err := shiftIDs(s, payload, "Select pending shifts to discard.")
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		if !slices.ContainsFunc(s.POS.Shifts, func(r Shift) bool { return r.ID == id && !r.Approved && shiftPeriod(r.Date, s.Run.Month) }) {
			return "", invalid("Only current, unapproved shifts can be discarded.")
		}
	}
	s.POS.Shifts = slices.DeleteFunc(s.POS.Shifts, func(r Shift) bool { return slices.Contains(ids, r.ID) })
	return "", nil
}

func shiftsApprove(s *State, payload []byte, _ Actor) (string, error) {
	ids, err := shiftIDs(s, payload, "Select shifts to approve.")
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		i := slices.IndexFunc(s.POS.Shifts, func(r Shift) bool { return r.ID == id && shiftPeriod(r.Date, s.Run.Month) })
		if i < 0 {
			return "", invalid("Current-cycle shift not found.")
		}
		s.POS.Shifts[i].Approved = true
	}
	return "", nil
}
