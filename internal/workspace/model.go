// Package workspace is the payroll domain: the workspace state a tenant owns, the commands that change it,
// the reads served from it and its encrypted storage.
//
// The JSON shape and the rules match payroll.payroll-ui (src/lib/demo/{model,pos,validation,endpoints}.ts),
// which runs the same commands in the browser when it is not connected. Change both together.
// All payments, filings and integrations are simulations.
package workspace

import (
	"encoding/json"
	"time"
)

// SchemaVersion is the version of the State JSON.
const SchemaVersion = 1

// DefaultEmployee is the first employee id; administrators' personal commands act on it when none is named.
const DefaultEmployee = "IZ001"

type OrgUnit struct {
	ID        string `json:"id"`
	ParentID  string `json:"parentId"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	CountryID string `json:"countryId,omitempty"`
}

type Organization struct {
	Units []OrgUnit `json:"units"`
}

type Branch struct {
	BusinessUnitID string `json:"businessUnitId,omitempty"`
	ID             string `json:"id"`
	Name           string `json:"name"`
	Code           string `json:"code"`
	Active         bool   `json:"active"`
}

type Shift struct {
	ID         string  `json:"id"`
	EmployeeID string  `json:"employeeId"`
	BranchID   string  `json:"branchId"`
	Date       string  `json:"date"`
	Hours      float64 `json:"hours"`
	Overtime   float64 `json:"overtime"`
	Approved   bool    `json:"approved"`
	// From and To are set for attendance received from POS, so that overlapping reports count once.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

type POS struct {
	Branches []Branch `json:"branches"`
	Shifts   []Shift  `json:"shifts"`
}

type Person struct {
	BusinessUnitID string   `json:"businessUnitId,omitempty"`
	ManagedUnitIDs []string `json:"managedUnitIds,omitempty"`
	BranchID       string   `json:"branchId,omitempty"`
	POSStaffID     string   `json:"posStaffId,omitempty"`
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Dept           string   `json:"dept"`
	Role           string   `json:"role"`
	CTC            float64  `json:"ctc"`
	Status         string   `json:"status"`
	PAN            string   `json:"pan"`
	Joined         string   `json:"joined"`
	Currency       string   `json:"currency"`
	Manager        string   `json:"manager"`
	CostCenter     string   `json:"costCenter"`
	Bank           string   `json:"bank"`
	IFSC           string   `json:"ifsc"`
	Email          string   `json:"email"`
	Onboarding     []string `json:"onboarding"`
	State          string   `json:"state"`
	// TaxRegime picks one of the country's regimes; empty is its default.
	TaxRegime string `json:"taxRegime,omitempty"`
}

type Request struct {
	ID         string   `json:"id"`
	EmployeeID string   `json:"employeeId"`
	Kind       string   `json:"kind"`
	Title      string   `json:"title"`
	Amount     float64  `json:"amount"`
	Status     string   `json:"status"`
	Level      int      `json:"level"`
	History    []string `json:"history"`
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	Days       *float64 `json:"days,omitempty"`
	LeaveType  string   `json:"leaveType,omitempty"`
	Receipt    string   `json:"receipt,omitempty"`
	Date       string   `json:"date,omitempty"`
	Category   string   `json:"category,omitempty"`
	NewCTC     *float64 `json:"newCtc,omitempty"`
	Message    string   `json:"message,omitempty"`
	Replies    []string `json:"replies,omitempty"`
}

type Adjustment struct {
	Bonus      float64 `json:"bonus"`
	Arrears    float64 `json:"arrears"`
	Overtime   float64 `json:"overtime"`
	Commission float64 `json:"commission"`
	Deduction  float64 `json:"deduction"`
	// LOPDays are loss-of-pay (unpaid) days, on a 30-day month.
	LOPDays float64 `json:"lopDays"`
}

// Amounts is one employee's pay for a cycle.
type Amounts struct {
	Basic      float64 `json:"basic"`
	HRA        float64 `json:"hra"`
	Special    float64 `json:"special"`
	Gross      float64 `json:"gross"`
	Overtime   float64 `json:"overtime"`
	PF         float64 `json:"pf"`
	ESI        float64 `json:"esi"`
	PT         float64 `json:"pt"`
	TDS        float64 `json:"tds"`
	Deductions float64 `json:"deductions"`
	Expenses   float64 `json:"expenses"`
	Net        float64 `json:"net"`
	// Lines are the contributions, levies and recoveries behind the figures.
	Lines []PayLine `json:"lines,omitempty"`
}

// PayLine is one contribution: what the employee pays and what the employer pays on top.
type PayLine struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Employee float64 `json:"employee"`
	Employer float64 `json:"employer"`
}

// Loan is a salary advance, loan or court order recovered from pay until the balance is zero.
type Loan struct {
	ID         string  `json:"id"`
	EmployeeID string  `json:"employeeId"`
	Title      string  `json:"title"`
	Monthly    float64 `json:"monthly"`
	Balance    float64 `json:"balance"`
}

// Queued is a disbursement waiting for the payroll worker.
type Queued struct {
	By string `json:"by"`
	At string `json:"at"`
}

type Run struct {
	Month       string                `json:"month"`
	Stage       int                   `json:"stage"`
	Adjustments map[string]Adjustment `json:"adjustments"`
	Paid        bool                  `json:"paid"`
	PaidAt      string                `json:"paidAt,omitempty"`
	// Snapshots is a pointer so that a paid cycle keeps the field even when it is empty.
	Snapshots *map[string]Amounts `json:"snapshots,omitempty"`
	Queued    *Queued             `json:"queued,omitempty"`
}

type Filing struct {
	Name      string  `json:"name"`
	Due       string  `json:"due"`
	Amount    float64 `json:"amount"`
	Status    string  `json:"status"`
	State     string  `json:"state"`
	Reference string  `json:"reference,omitempty"`
}

type Declaration struct {
	Amount float64 `json:"amount"`
	Proof  string  `json:"proof"`
}

type Audit struct {
	ID         string `json:"id"`
	At         string `json:"at"`
	Actor      string `json:"actor"`
	Action     string `json:"action"`
	EmployeeID string `json:"employeeId,omitempty"`
}

type Settings struct {
	Role          string   `json:"role"`
	Levels        []string `json:"levels"`
	MFA           bool     `json:"mfa"`
	SSO           bool     `json:"sso"`
	Privacy       bool     `json:"privacy"`
	Notifications bool     `json:"notifications"`
}

type Integration struct {
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	SyncedAt  string `json:"syncedAt"`
}

type Notification struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Read bool   `json:"read"`
}

// State is a tenant's whole workspace.
type State struct {
	Organization         Organization                      `json:"organization"`
	EmployeeProfiles     map[string]map[string]string      `json:"employeeProfiles"`
	EmployeeDeclarations map[string]map[string]Declaration `json:"employeeDeclarations"`
	POS                  POS                               `json:"pos"`
	People               []Person                          `json:"people"`
	Requests             []Request                         `json:"requests"`
	Run                  Run                               `json:"run"`
	Runs                 []Run                             `json:"runs"`
	Filings              []Filing                          `json:"filings"`
	Profile              map[string]string                 `json:"profile"`
	Declarations         map[string]Declaration            `json:"declarations"`
	Audit                []Audit                           `json:"audit"`
	Settings             Settings                          `json:"settings"`
	Integrations         []Integration                     `json:"integrations"`
	Notifications        []Notification                    `json:"notifications"`
	Loans                []Loan                            `json:"loans,omitempty"`
	// Rules are the organization's own country rules, replacing the database defaults. A view sent to a
	// client holds the rules in force for every country instead (WithRules).
	Rules       map[string]CountryRules `json:"rules,omitempty"`
	CustomRules []string                `json:"customRules,omitempty"`
	// Inbox holds events from other services that are not applied; Received the ids that are done.
	Inbox    []InboxItem `json:"inbox,omitempty"`
	Received []string    `json:"received,omitempty"`
}

// Empty is a tenant's workspace before anything has been entered; the payroll month is now's.
func Empty(now time.Time) *State {
	s := &State{
		Run:          Run{Month: now.UTC().Format("January 2006")},
		Profile:      map[string]string{},
		Declarations: map[string]Declaration{},
		Settings:     Settings{Role: "HR Admin", Levels: []string{"Manager", "HR", "Finance"}, Privacy: true, Notifications: true},
	}
	for _, key := range profileKeys {
		s.Profile[key] = ""
	}
	for key := range declarationLimits {
		s.Declarations[key] = Declaration{}
	}
	s.normalize()
	return s
}

// Clone is a deep copy.
func (s *State) Clone() *State {
	raw, err := json.Marshal(s)
	if err != nil {
		panic("workspace: state does not encode: " + err.Error())
	}
	out := &State{}
	if err := json.Unmarshal(raw, out); err != nil {
		panic("workspace: state does not decode: " + err.Error())
	}
	out.normalize()
	return out
}

func list[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

func dict[K comparable, V any](v map[K]V) map[K]V {
	if v == nil {
		return map[K]V{}
	}
	return v
}

// normalize replaces nil slices and maps, which would be sent as null, with empty ones.
func (s *State) normalize() {
	s.Organization.Units = list(s.Organization.Units)
	s.EmployeeProfiles = dict(s.EmployeeProfiles)
	s.EmployeeDeclarations = dict(s.EmployeeDeclarations)
	s.POS.Branches, s.POS.Shifts = list(s.POS.Branches), list(s.POS.Shifts)
	s.People, s.Requests, s.Runs = list(s.People), list(s.Requests), list(s.Runs)
	for i := range s.People {
		s.People[i].Onboarding = list(s.People[i].Onboarding)
	}
	for i := range s.Requests {
		s.Requests[i].History = list(s.Requests[i].History)
	}
	s.Run.Adjustments = dict(s.Run.Adjustments)
	for i := range s.Runs {
		s.Runs[i].Adjustments = dict(s.Runs[i].Adjustments)
	}
	s.Filings, s.Audit = list(s.Filings), list(s.Audit)
	s.Profile, s.Declarations = dict(s.Profile), dict(s.Declarations)
	s.Settings.Levels = list(s.Settings.Levels)
	s.Integrations, s.Notifications = list(s.Integrations), list(s.Notifications)
}
