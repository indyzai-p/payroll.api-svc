package workspace

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"
)

var countryCurrency = map[string]string{"IN": "INR", "US": "USD", "GB": "GBP", "DE": "EUR"}

func nonNegative(v ...float64) bool { return slices.Min(v) >= 0 }

func unique[T any](items []T, key func(T) string) bool {
	seen := map[string]bool{}
	for _, item := range items {
		if seen[key(item)] {
			return false
		}
		seen[key(item)] = true
	}
	return true
}

func complete(profile map[string]string) bool {
	return !slices.ContainsFunc(profileKeys, func(k string) bool { _, ok := profile[k]; return !ok })
}

func declared(d map[string]Declaration) bool {
	for key := range declarationLimits {
		if _, ok := d[key]; !ok {
			return false
		}
	}
	for _, item := range d {
		if item.Amount < 0 {
			return false
		}
	}
	return true
}

// Validate checks the whole workspace. It matches demoStateSchema of the UI, which refuses to install a
// state that fails these checks.
func (s *State) Validate() error {
	fail := func(msg string) error { return errors.New(msg) }

	units := map[string]OrgUnit{}
	for _, u := range s.Organization.Units {
		if u.ID == "" || u.Name == "" || (u.Kind != "organization" && u.Kind != "business-unit") {
			return fail("invalid organization unit")
		}
		if u.CountryID != "" && countryCurrency[u.CountryID] == "" {
			return fail("unknown country")
		}
		units[u.ID] = u
	}
	if len(units) != len(s.Organization.Units) {
		return fail("duplicate organization units")
	}
	for _, u := range units {
		seen := map[string]bool{u.ID: true}
		for parent := u.ParentID; parent != ""; parent = units[parent].ParentID {
			if _, ok := units[parent]; !ok || seen[parent] {
				return fail("invalid organization hierarchy")
			}
			seen[parent] = true
		}
		if u.Kind == "business-unit" && u.CountryID == "" {
			return fail("business unit requires a country")
		}
	}

	people := map[string]Person{}
	staff := map[string]bool{}
	for _, p := range s.People {
		if p.ID == "" || p.Name == "" || !(p.CTC > 0) || !slices.Contains(currencies, p.Currency) ||
			!slices.Contains([]string{"Active", "On Notice", "Exited"}, p.Status) {
			return fail("invalid employee")
		}
		people[p.ID] = p
		if p.BusinessUnitID != "" {
			if u, ok := units[p.BusinessUnitID]; !ok || u.Kind != "business-unit" || countryCurrency[u.CountryID] != p.Currency {
				return fail("employee unit/currency mismatch")
			}
		}
		for _, id := range p.ManagedUnitIDs {
			if _, ok := units[id]; !ok {
				return fail("unknown HR hierarchy scope")
			}
		}
		if p.POSStaffID != "" {
			if staff[p.POSStaffID] {
				return fail("duplicate POS staff IDs")
			}
			staff[p.POSStaffID] = true
		}
	}
	if len(people) != len(s.People) {
		return fail("employees must be unique")
	}
	known := func(id string) bool { _, ok := people[id]; return ok }
	for _, p := range s.People {
		visited := map[string]bool{p.ID: true}
		for manager := p.Manager; manager != ""; manager = people[manager].Manager {
			if !known(manager) || visited[manager] {
				return fail("unknown manager or cyclic reporting hierarchy")
			}
			visited[manager] = true
		}
	}

	if !complete(s.Profile) || !declared(s.Declarations) {
		return fail("incomplete profile or declarations")
	}
	for id, p := range s.EmployeeProfiles {
		if !known(id) || !complete(p) {
			return fail("invalid employee profile")
		}
	}
	for id, d := range s.EmployeeDeclarations {
		if !known(id) || !declared(d) {
			return fail("invalid employee declarations")
		}
	}
	for _, a := range s.Audit {
		if a.EmployeeID != "" && !known(a.EmployeeID) {
			return fail("unknown audit employee")
		}
	}

	branches := map[string]bool{}
	for _, b := range s.POS.Branches {
		if b.ID == "" || b.Name == "" || !codeRE.MatchString(b.Code) {
			return fail("invalid store")
		}
		if b.BusinessUnitID != "" && units[b.BusinessUnitID].Kind != "business-unit" {
			return fail("unknown store business unit")
		}
		branches[b.ID] = true
	}
	if len(branches) != len(s.POS.Branches) || !unique(s.POS.Branches, func(b Branch) string { return b.Code }) {
		return fail("duplicate stores")
	}
	for _, p := range s.People {
		if p.BranchID != "" && !branches[p.BranchID] {
			return fail("unknown employee store")
		}
	}
	if !unique(s.POS.Shifts, func(r Shift) string { return r.ID }) {
		return fail("duplicate shifts")
	}
	daily := map[string]float64{}
	for _, r := range s.POS.Shifts {
		if _, err := time.Parse(time.DateOnly, r.Date); err != nil || r.ID == "" || !known(r.EmployeeID) || !branches[r.BranchID] ||
			r.Hours < 0 || r.Hours > 24 || r.Overtime < 0 || r.Overtime > 24 {
			return fail("invalid shift")
		}
		key := r.EmployeeID + ":" + r.Date
		if daily[key] += r.Hours + r.Overtime; daily[key] > 24 {
			return fail("invalid daily shift hours")
		}
	}

	if !slices.Contains([]string{"HR Admin", "Finance", "Manager", "Employee"}, s.Settings.Role) {
		return fail("unknown role")
	}
	if len(s.Settings.Levels) == 0 || !unique(s.Settings.Levels, func(l string) string { return l }) {
		return fail("invalid approval levels")
	}
	if !unique(s.Requests, func(r Request) string { return r.ID }) {
		return fail("duplicate request IDs")
	}
	for _, r := range s.Requests {
		if !known(r.EmployeeID) || r.Amount < 0 || r.Level < 0 ||
			(r.Days != nil && *r.Days < 0) || (r.NewCTC != nil && *r.NewCTC <= 0) ||
			(r.Status == "Pending" && r.Level >= len(s.Settings.Levels)) {
			return fail("invalid request")
		}
	}
	for _, f := range s.Filings {
		if f.Amount < 0 {
			return fail("invalid filing")
		}
	}

	for country, r := range s.Rules {
		if !slices.Contains(countries, country) || r.Country != country {
			return fail("unknown rules country")
		}
		if err := r.check(); err != nil {
			return err
		}
	}
	if !unique(s.Loans, func(l Loan) string { return l.ID }) {
		return fail("duplicate loans")
	}
	for _, l := range s.Loans {
		if l.ID == "" || !known(l.EmployeeID) || !nonNegative(l.Monthly, l.Balance) {
			return fail("invalid loan")
		}
	}

	if !unique(s.Runs, func(r Run) string { return r.Month }) {
		return fail("duplicate payroll periods")
	}
	for _, cycle := range append([]Run{s.Run}, s.Runs...) {
		if cycle.Month == "" || cycle.Stage < 0 || cycle.Stage > 4 {
			return fail("invalid payroll cycle")
		}
		for id, a := range cycle.Adjustments {
			if !known(id) || !nonNegative(a.Bonus, a.Arrears, a.Overtime, a.Commission, a.Deduction, a.LOPDays) || a.LOPDays > 30 {
				return fail("invalid payroll input")
			}
		}
		if cycle.Paid {
			if _, err := time.Parse(time.RFC3339Nano, cycle.PaidAt); err != nil || cycle.Stage != 4 || cycle.Snapshots == nil {
				return fail("incomplete paid payroll")
			}
		} else if cycle.PaidAt != "" || cycle.Snapshots != nil {
			return fail("unpaid payroll contains payment records")
		}
		if cycle.Snapshots == nil {
			continue
		}
		for id, a := range *cycle.Snapshots {
			if !known(id) || !nonNegative(a.Basic, a.HRA, a.Special, a.Gross, a.Overtime, a.PF, a.ESI, a.PT, a.TDS, a.Deductions, a.Expenses, a.Net) {
				return fail("invalid payment")
			}
			if math.Abs(a.Net-(a.Gross-a.Deductions+a.Expenses)) > 0.01 {
				return fail("inconsistent payment totals")
			}
		}
	}
	var recorded *Run
	for i := range s.Runs {
		if !s.Runs[i].Paid {
			return fail("payroll history must contain completed payments")
		}
		if s.Runs[i].Month == s.Run.Month {
			recorded = &s.Runs[i]
		}
	}
	if s.Run.Paid {
		a, _ := json.Marshal(s.Run)
		b, _ := json.Marshal(recorded)
		if string(a) != string(b) {
			return fail("current payment differs from history")
		}
	} else if recorded != nil {
		return fail("current period has already been paid")
	}
	return nil
}
