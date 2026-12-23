package workspace

// Access control from the auth service's organization tree. It exists only here: the UI's own engine is a
// local simulation with no identities.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

// Access levels.
const (
	AccessAdmin    = "admin"    // the whole tenant
	AccessHR       = "hr"       // the units the user manages, and their own record
	AccessEmployee = "employee" // their own record
)

// Node is a unit of the auth service's organization tree with the caller's effective role on it.
type Node struct {
	ID       string
	ParentID string
	Name     string
	Code     string
	MyRole   string // org_admin, manager, member, viewer or empty
}

// Access is what one user may see and change in a tenant's workspace.
type Access struct {
	Role       string   `json:"role"`
	EmployeeID string   `json:"employeeId"`
	UnitIDs    []string `json:"unitIds"`
	// POS is whether the organization uses the POS app; set per request.
	POS bool `json:"pos"`
}

var forbidden = &Error{http.StatusForbidden, "This is outside your payroll access."}

var countries = []string{"IN", "US", "GB", "DE"}

// defaultCountry is used for an auth unit that names none and has no parent with one.
const defaultCountry = "IN"

func codeCountry(code string) string {
	head, _, _ := strings.Cut(strings.ToUpper(code), "-")
	if slices.Contains(countries, head) {
		return head
	}
	return ""
}

// SyncOrganization mirrors the auth tree into the workspace's units: a root for the tenant and one business
// unit per node, with the node's id. A node's country comes from a code such as "US" or "US-WEST", else
// from the parent. Workspace units that employees or stores still refer to are kept. With an empty tree
// the workspace keeps its own units.
func (s *State) SyncOrganization(tenantID, tenantName string, nodes []Node) {
	if len(nodes) == 0 {
		// Employees need a unit: until there is a tree, the organization has one.
		if len(s.Organization.Units) == 0 {
			if tenantName == "" {
				tenantName = "Organization"
			}
			s.Organization.Units = []OrgUnit{
				{ID: tenantID, Name: tenantName, Kind: "organization"},
				{ID: tenantID + "-main", ParentID: tenantID, Name: "Head office", Kind: "business-unit", CountryID: defaultCountry},
			}
		}
		return
	}
	old := map[string]OrgUnit{}
	for _, u := range s.Organization.Units {
		old[u.ID] = u
	}
	used := map[string]bool{}
	for _, p := range s.People {
		used[unitOf(p)] = true
		for _, id := range p.ManagedUnitIDs {
			used[id] = true
		}
	}
	for _, b := range s.POS.Branches {
		used[b.BusinessUnitID] = true
	}
	byID := map[string]Node{}
	for _, n := range nodes {
		byID[n.ID] = n
	}
	var country func(n Node, depth int) string
	country = func(n Node, depth int) string {
		// A unit with employees keeps its country: their currency must match it.
		if u, ok := old[n.ID]; ok && used[n.ID] && u.CountryID != "" {
			return u.CountryID
		}
		if c := codeCountry(n.Code); c != "" {
			return c
		}
		if parent, ok := byID[n.ParentID]; ok && depth < 32 {
			return country(parent, depth+1)
		}
		return defaultCountry
	}
	if tenantName == "" {
		tenantName = "Organization"
	}
	units := []OrgUnit{{ID: tenantID, Name: tenantName, Kind: "organization"}}
	added := map[string]bool{tenantID: true}
	for _, n := range nodes {
		parent := n.ParentID
		if _, ok := byID[parent]; !ok {
			parent = tenantID
		}
		units = append(units, OrgUnit{ID: n.ID, ParentID: parent, Name: n.Name, Kind: "business-unit", CountryID: country(n, 0)})
		added[n.ID] = true
	}
	var keep func(id string)
	keep = func(id string) {
		u, ok := old[id]
		if !ok || added[id] {
			return
		}
		added[id] = true
		keep(u.ParentID)
		if u.ParentID != "" && !added[u.ParentID] {
			u.ParentID = tenantID
		}
		units = append(units, u)
	}
	for _, u := range s.Organization.Units {
		if used[u.ID] {
			keep(u.ID)
		}
	}
	s.Organization.Units = units
}

// unitOf is the unit an employee belongs to (hierarchy.ts personUnit).
func unitOf(p Person) string {
	if p.BusinessUnitID != "" {
		return p.BusinessUnitID
	}
	return map[string]string{"INR": "bu-in", "USD": "bu-us", "GBP": "bu-gb", "EUR": "bu-de"}[p.Currency]
}

// ResolveAccess decides what a member of the tenant may do. Their employee record is the one with their
// sign-in email. ok is false when they have no payroll access at all.
func (s *State) ResolveAccess(admin bool, email string, nodes []Node) (a Access, ok bool) {
	matches := 0
	for _, p := range s.People {
		if email != "" && strings.EqualFold(strings.TrimSpace(p.Email), strings.TrimSpace(email)) {
			a.EmployeeID = p.ID
			matches++
		}
	}
	// Two records with one address identify nobody.
	if matches != 1 {
		a.EmployeeID = ""
	}
	a.UnitIDs = []string{}
	if admin {
		a.Role = AccessAdmin
		return a, true
	}
	for _, n := range nodes {
		if n.MyRole == "org_admin" || n.MyRole == "manager" {
			a.UnitIDs = append(a.UnitIDs, n.ID)
		}
	}
	switch {
	case len(a.UnitIDs) > 0:
		a.Role = AccessHR
	case a.EmployeeID != "":
		a.Role = AccessEmployee
	default:
		return a, false
	}
	return a, true
}

// scope is the employees a manages.
func (s *State) scope(a Access) map[string]bool {
	ids := map[string]bool{}
	for _, p := range s.People {
		if slices.Contains(a.UnitIDs, unitOf(p)) {
			ids[p.ID] = true
		}
	}
	return ids
}

func only[V any](m map[string]V, ids map[string]bool) map[string]V {
	out := map[string]V{}
	for k, v := range m {
		if ids[k] {
			out[k] = v
		}
	}
	return out
}

// mask hides all but the last four characters of an identifier or account number.
func mask(v string) string {
	r := []rune(v)
	keep := 0
	if len(r) > 4 {
		keep = 4
	}
	return strings.Repeat("•", len(r)-keep) + string(r[len(r)-keep:])
}

// Unmask restores the stored PAN and bank account when an employee is saved with the masked values the
// caller was shown, so that editing a record does not require knowing them.
func (s *State) Unmask(name string, payload []byte) []byte {
	var fields map[string]json.RawMessage
	if name != "employee.save" || json.Unmarshal(payload, &fields) != nil {
		return payload
	}
	var id string
	if json.Unmarshal(fields["id"], &id) != nil {
		return payload
	}
	p := s.person(strings.TrimSpace(id))
	if p == nil {
		return payload
	}
	for key, stored := range map[string]string{"pan": p.PAN, "bank": p.Bank} {
		var sent string
		if stored != "" && json.Unmarshal(fields[key], &sent) == nil && sent == mask(stored) {
			fields[key], _ = json.Marshal(stored)
		}
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return payload
	}
	return out
}

// Project returns the part of the workspace a may see (hierarchy.ts projectWorkspace, plus tenant-wide
// sections removed for non-administrators). s is not changed.
func (s *State) Project(a Access, user string) *State {
	if a.Role == AccessAdmin {
		return s
	}
	out := s.Clone()
	out.Inbox, out.Received = nil, nil
	ids := out.scope(a)
	if a.EmployeeID != "" {
		ids[a.EmployeeID] = true
	}
	branches := map[string]bool{}
	out.People = filter(out.People, func(p Person) bool {
		if ids[p.ID] && p.BranchID != "" {
			branches[p.BranchID] = true
		}
		return ids[p.ID]
	})
	// Only administrators, who run payments, see other people's PAN and bank account.
	for i := range out.People {
		if p := &out.People[i]; p.ID != a.EmployeeID {
			p.PAN, p.Bank = mask(p.PAN), mask(p.Bank)
		}
	}
	// A reporting line to someone outside the view would dangle.
	for i := range out.People {
		if !ids[out.People[i].Manager] {
			out.People[i].Manager = ""
		}
	}
	out.EmployeeProfiles = only(out.EmployeeProfiles, ids)
	out.EmployeeDeclarations = only(out.EmployeeDeclarations, ids)
	for id, profile := range out.EmployeeProfiles {
		if id != a.EmployeeID {
			profile["PAN"], profile["Bank account"] = mask(profile["PAN"]), mask(profile["Bank account"])
		}
	}
	out.Requests = filter(out.Requests, func(r Request) bool { return ids[r.EmployeeID] })
	out.Audit = filter(out.Audit, func(e Audit) bool { return e.Actor == user || ids[e.EmployeeID] })
	if !ids[DefaultEmployee] {
		// Blank rather than absent: clients require every field.
		out.Profile = map[string]string{}
		for _, key := range profileKeys {
			out.Profile[key] = ""
		}
		for key := range out.Declarations {
			out.Declarations[key] = Declaration{}
		}
	}
	if a.EmployeeID != DefaultEmployee && ids[DefaultEmployee] {
		out.Profile["PAN"], out.Profile["Bank account"] = mask(out.Profile["PAN"]), mask(out.Profile["Bank account"])
	}
	trim := func(r *Run) {
		r.Adjustments = only(r.Adjustments, ids)
		if r.Snapshots != nil {
			snap := only(*r.Snapshots, ids)
			r.Snapshots = &snap
		}
	}
	trim(&out.Run)
	for i := range out.Runs {
		trim(&out.Runs[i])
	}
	out.POS.Branches = filter(out.POS.Branches, func(b Branch) bool {
		return branches[b.ID] || slices.Contains(a.UnitIDs, b.BusinessUnitID)
	})
	out.POS.Shifts = filter(out.POS.Shifts, func(r Shift) bool { return ids[r.EmployeeID] })
	out.Loans = filter(out.Loans, func(l Loan) bool { return ids[l.EmployeeID] })
	out.Filings, out.Integrations = []Filing{}, []Integration{}
	if a.Role == AccessEmployee {
		out.Notifications = []Notification{}
	}
	out.normalize()
	return out
}

// selfService commands act on the user's own record.
var selfService = []string{"profile.save", "tax.save", "tax.regime", "request.submit", "request.cancel", "support.reply", "notifications.read"}

var adminOnly = []string{"rules.save", "rules.reset", "workspace.reset", "backup.restore", "settings.save", "integration.toggle", "integration.sync",
	"filing.state", "filing.submit", "payroll.advance", "payroll.new"}

// Permit rejects a command a's role never allows.
func (a Access) Permit(name string) error {
	switch {
	case a.Role == AccessAdmin:
		return nil
	case a.Role == AccessHR && !slices.Contains(adminOnly, name):
		return nil
	case a.Role == AccessEmployee && slices.Contains(selfService, name):
		return nil
	}
	return forbidden
}

// same compares the stored form, so that an empty and an absent list are not a change.
func same(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

// changed returns the keys whose value differs between before and after, including added and removed ones.
func changed[V any](before, after map[string]V) []string {
	out := []string{}
	for k, v := range before {
		if w, ok := after[k]; !ok || !same(v, w) {
			out = append(out, k)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

func index[T any](rows []T, key func(T) string) map[string]T {
	out := map[string]T{}
	for _, r := range rows {
		out[key(r)] = r
	}
	return out
}

// changesOwnPay reports whether a command raises or approves something for the user running it: their own
// salary, status, payment inputs, attendance or requests (segregation of duties).
func changesOwnPay(id, name string, before, after *State) bool {
	if was, is := before.person(id), after.person(id); was != nil && is != nil &&
		name != "profile.save" && name != "employee.onboard" && name != "tax.regime" && !same(was, is) {
		return true
	}
	if !same(before.Run.Adjustments[id], after.Run.Adjustments[id]) {
		return true
	}
	loans := func(s *State) []Loan { return filter(s.Loans, func(l Loan) bool { return l.EmployeeID == id }) }
	if !same(loans(before), loans(after)) {
		return true
	}
	own := func(s *State) []Shift { return filter(s.POS.Shifts, func(r Shift) bool { return r.EmployeeID == id }) }
	if !same(own(before), own(after)) {
		return true
	}
	if name != "request.decide" {
		return false
	}
	requests := func(s *State) []Request {
		return filter(s.Requests, func(r Request) bool { return r.EmployeeID == id })
	}
	return !same(requests(before), requests(after))
}

// Guard checks what a command actually changed, so that it holds however the payload named its target.
func Guard(a Access, name string, before, after *State) error {
	if a.Role == AccessAdmin {
		return nil
	}
	managed := before.scope(a)
	// Employees the command may act on: those managed, and oneself for self-service.
	ids := before.scope(a)
	if a.EmployeeID != "" && slices.Contains(selfService, name) {
		ids[a.EmployeeID] = true
	}
	if !same(before.Organization, after.Organization) || !same(before.Settings, after.Settings) ||
		!same(before.Filings, after.Filings) || !same(before.Integrations, after.Integrations) ||
		!same(before.Runs, after.Runs) || before.Run.Month != after.Run.Month || before.Run.Stage != after.Run.Stage ||
		before.Run.Paid != after.Run.Paid || before.Run.PaidAt != after.Run.PaidAt || !same(before.Rules, after.Rules) ||
		!same(before.Run.Queued, after.Run.Queued) {
		return forbidden
	}

	if a.EmployeeID != "" && changesOwnPay(a.EmployeeID, name, before, after) {
		return &Error{http.StatusForbidden, "Someone else must approve or change your own pay."}
	}

	person := func(p Person) string { return p.ID }
	was, is := index(before.People, person), index(after.People, person)
	for _, id := range changed(was, is) {
		old, existed := was[id]
		new, exists := is[id]
		switch {
		case !exists || !slices.Equal(old.ManagedUnitIDs, new.ManagedUnitIDs):
			return forbidden
		case name == "tax.regime" && id == a.EmployeeID:
		case name == "profile.save" && id == a.EmployeeID:
			// The email links the record to the sign-in account.
			if !strings.EqualFold(old.Email, new.Email) && !managed[id] {
				return &Error{http.StatusForbidden, "Your email is managed by HR."}
			}
		case a.Role != AccessHR || !slices.Contains(a.UnitIDs, unitOf(new)) || existed && !managed[id]:
			return forbidden
		}
	}

	request := func(r Request) string { return r.ID }
	wasR, isR := index(before.Requests, request), index(after.Requests, request)
	for _, id := range changed(wasR, isR) {
		old, existed := wasR[id]
		new, exists := isR[id]
		if !exists || !ids[new.EmployeeID] || existed && !ids[old.EmployeeID] ||
			!existed && new.Kind == "Salary Change" && !managed[new.EmployeeID] {
			return forbidden
		}
	}

	keys := changed(before.EmployeeProfiles, after.EmployeeProfiles)
	keys = append(keys, changed(before.EmployeeDeclarations, after.EmployeeDeclarations)...)
	keys = append(keys, changed(before.Run.Adjustments, after.Run.Adjustments)...)
	var snapshots [2]map[string]Amounts
	if before.Run.Snapshots != nil {
		snapshots[0] = *before.Run.Snapshots
	}
	if after.Run.Snapshots != nil {
		snapshots[1] = *after.Run.Snapshots
	}
	keys = append(keys, changed(snapshots[0], snapshots[1])...)
	if !same(before.Profile, after.Profile) || !same(before.Declarations, after.Declarations) {
		keys = append(keys, DefaultEmployee)
	}
	for _, id := range keys {
		if !ids[id] {
			return forbidden
		}
	}

	loan := func(l Loan) string { return l.ID }
	wasL, isL := index(before.Loans, loan), index(after.Loans, loan)
	for _, id := range changed(wasL, isL) {
		old, existed := wasL[id]
		new, exists := isL[id]
		if existed && !managed[old.EmployeeID] || exists && !managed[new.EmployeeID] {
			return forbidden
		}
	}
	// Each approval level needs a different person.
	if name == "request.decide" && len(after.Audit) > 0 {
		for _, r := range after.Requests {
			i := slices.IndexFunc(before.Requests, func(o Request) bool { return o.ID == r.ID })
			if i >= 0 && r.Level > before.Requests[i].Level && slices.ContainsFunc(before.Audit, func(e Audit) bool {
				return e.Action == "request.decide · "+r.ID && e.Actor == after.Audit[0].Actor
			}) {
				return &Error{http.StatusForbidden, "Another person must give the next approval."}
			}
		}
	}

	branch := func(b Branch) string { return b.ID }
	wasB, isB := index(before.POS.Branches, branch), index(after.POS.Branches, branch)
	for _, id := range changed(wasB, isB) {
		old, existed := wasB[id]
		new, exists := isB[id]
		if !exists || !slices.Contains(a.UnitIDs, new.BusinessUnitID) || existed && !slices.Contains(a.UnitIDs, old.BusinessUnitID) {
			return forbidden
		}
	}
	shift := func(r Shift) string { return r.ID }
	wasS, isS := index(before.POS.Shifts, shift), index(after.POS.Shifts, shift)
	for _, id := range changed(wasS, isS) {
		old, existed := wasS[id]
		new, exists := isS[id]
		if existed && !managed[old.EmployeeID] || exists && !managed[new.EmployeeID] {
			return forbidden
		}
	}
	return nil
}
