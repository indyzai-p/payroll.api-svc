package workspace

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Error is a failure the caller may see, with its HTTP status.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func invalid(msg string) error { return &Error{http.StatusUnprocessableEntity, msg} }

func notFound(msg string) error { return &Error{http.StatusNotFound, msg} }

// Actor is who runs a command and when.
type Actor struct {
	// User is the authenticated auth-service user, recorded in the audit trail.
	User string
	// Employee is the sample employee personal commands act on (?employeeId=).
	Employee string
	Now      time.Time
}

func (a Actor) stamp() string { return a.Now.UTC().Format("2006-01-02T15:04:05.000Z") }

func (a Actor) millis() string { return strconv.FormatInt(a.Now.UnixMilli(), 10) }

var (
	panRE   = regexp.MustCompile(`^[A-Z]{5}\d{4}[A-Z]$`)
	emailRE = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	bankRE  = regexp.MustCompile(`^\d{4,18}$`)
	ifscRE  = regexp.MustCompile(`^[A-Z]{4}0[A-Z0-9]{6}$`)
	codeRE  = regexp.MustCompile(`^[A-Z0-9_-]{2,16}$`)

	currencies  = []string{"INR", "USD", "EUR", "GBP"}
	taxStates   = []string{"Karnataka", "Maharashtra", "Tamil Nadu", "Delhi"}
	onboardings = []string{"Identity", "Bank details", "Contract"}
)

type command func(s *State, payload []byte, actor Actor) (target string, err error)

var commands map[string]command

func init() {
	commands = map[string]command{
		"pos.branch.save":     branchSave,
		"pos.employee.assign": employeeAssign,
		"pos.shifts.import":   shiftsImport,
		"pos.shifts.remove":   shiftsRemove,
		"pos.shifts.approve":  shiftsApprove,
		"employee.save":       employeeSave,
		"employee.exit":       employeeExit,
		"employee.onboard":    employeeOnboard,
		"payroll.adjust":      payrollAdjust,
		"payroll.advance":     payrollAdvance,
		"payroll.new":         payrollNew,
		"request.submit":      requestSubmit,
		"request.decide":      requestDecide,
		"request.cancel":      requestCancel,
		"support.reply":       supportReply,
		"profile.save":        profileSave,
		"tax.save":            taxSave,
		"filing.submit":       filingSubmit,
		"filing.state":        filingState,
		"settings.save":       settingsSave,
		"integration.toggle":  integrationToggle,
		"integration.sync":    integrationSync,
		"notifications.read":  notificationsRead,
		"loan.save":           loanSave,
		"tax.regime":          taxRegime,
		"rules.save":          rulesSave,
		"rules.reset":         rulesReset,
		// employee.bulk and backup.restore write their own audit entries; see Apply.
		"employee.bulk":  nil,
		"backup.restore": nil,
	}
}

// CommandNames lists every command, sorted; "a.b.c" is served at POST a/b/c.
func CommandNames() []string {
	out := make([]string, 0, len(commands))
	for n := range commands {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// Apply runs one command on a copy of source and returns the new, validated state. source is not changed,
// so a rejected command or bulk import never applies partially.
func Apply(source *State, name string, payload []byte, actor Actor) (*State, error) {
	run, ok := commands[name]
	if !ok {
		return nil, notFound("Unknown operation.")
	}
	if actor.Employee == "" {
		actor.Employee = DefaultEmployee
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		payload = []byte("{}")
	}
	var next *State
	var err error
	switch name {
	case "employee.bulk":
		next, err = employeeBulk(source, payload, actor)
	case "backup.restore":
		next, err = backupRestore(payload, actor)
		if err == nil {
			// A backup holds no event data: keep what has arrived.
			next.Inbox, next.Received = source.Clone().Inbox, slices.Clone(source.Received)
		}
	default:
		next = source.Clone()
		var target string
		if target, err = run(next, payload, actor); err == nil {
			next.record(name, target, actor)
		}
	}
	if err != nil {
		return nil, err
	}
	next.normalize()
	if err := next.Validate(); err != nil {
		return nil, invalid("Operation would create an invalid workspace.")
	}
	return next, nil
}

func (s *State) record(name, target string, actor Actor) {
	entry := Audit{
		ID: "AUD-" + actor.millis() + "-" + strconv.Itoa(len(s.Audit)),
		At: actor.stamp(), Actor: actor.User, Action: name,
	}
	if target != "" {
		entry.Action += " · " + target
	}
	if name == "profile.save" || name == "tax.save" {
		entry.EmployeeID = actor.Employee
	}
	s.Audit = append([]Audit{entry}, s.Audit...)
	if name != "notifications.read" && name != "payroll.adjust" {
		s.Notifications = append([]Notification{{
			ID: "N-" + actor.millis() + "-" + strconv.Itoa(len(s.Notifications)), Text: strings.ReplaceAll(name, ".", " ") + " completed",
		}}, s.Notifications...)
	}
}

// decode reads a command payload into v, refusing unknown fields, and requires the listed keys.
func decode(payload []byte, v any, required ...string) error {
	d := json.NewDecoder(bytes.NewReader(payload))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return invalid(te.Field + ": wrong type")
		}
		return invalid(strings.TrimPrefix(err.Error(), "json: "))
	}
	if _, err := d.Token(); err != io.EOF {
		return invalid("Send a single JSON object.")
	}
	if len(required) == 0 {
		return nil
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(payload, &keys); err != nil {
		return invalid("Send a JSON object.")
	}
	for _, k := range required {
		if raw, ok := keys[k]; !ok || string(raw) == "null" {
			return invalid(k + ": required")
		}
	}
	return nil
}

// text trims v and refuses an empty result.
func text(field string, v *string) error {
	if *v = strings.TrimSpace(*v); *v == "" {
		return invalid(field + ": required")
	}
	return nil
}

// locked reports whether payment inputs are frozen (approval or later).
func (s *State) locked() bool { return s.Run.Stage >= 3 }

var errLocked = invalid("Start a new payroll cycle before changing locked payment inputs.")

// employee.save

func employeeSave(s *State, payload []byte, actor Actor) (string, error) {
	if s.locked() {
		return "", errLocked
	}
	var keys struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(payload, &keys); err != nil {
		return "", invalid("Send a JSON object.")
	}
	id := strings.TrimSpace(keys.ID)
	existing := s.person(id)
	// Decoding onto a copy of the stored record keeps the fields the form does not send.
	var p Person
	if id != "" && existing != nil {
		p = *existing
		p.ManagedUnitIDs, p.Onboarding = slices.Clone(p.ManagedUnitIDs), slices.Clone(p.Onboarding)
	}
	if err := decode(payload, &p, "name", "dept", "role", "ctc", "pan", "currency", "manager", "costCenter", "bank", "ifsc", "email", "state"); err != nil {
		return "", err
	}
	p.ID, p.POSStaffID = id, strings.TrimSpace(p.POSStaffID)
	if _, err := time.Parse(time.DateOnly, p.Joined); p.Joined != "" && err != nil {
		return "", invalid("Enter the joining date as YYYY-MM-DD.")
	}
	if _, ok := s.rulesFor(countryOf(p.Currency), "").IncomeTax.Regimes[p.TaxRegime]; p.TaxRegime != "" && !ok {
		return "", invalid("Unknown tax regime.")
	}
	if strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Role) == "" || !(p.CTC > 0) {
		return "", invalid("Name, role and a positive annual salary are required.")
	}
	if p.Currency == "INR" && !panRE.MatchString(p.PAN) {
		return "", invalid("Enter a valid PAN (for example ABCPS1234K).")
	}
	if !emailRE.MatchString(p.Email) {
		return "", invalid("Enter a valid email address.")
	}
	if id != "" && p.Manager == id {
		return "", invalid("An employee cannot manage themselves.")
	}
	visited := map[string]bool{}
	for manager := p.Manager; manager != ""; {
		if (id != "" && manager == id) || visited[manager] {
			return "", invalid("Reporting hierarchy cannot contain a cycle.")
		}
		visited[manager] = true
		m := s.person(manager)
		if m == nil {
			break
		}
		manager = m.Manager
	}
	if !slices.Contains(currencies, p.Currency) {
		return "", invalid("Select a supported currency.")
	}
	if !bankRE.MatchString(p.Bank) || (p.Currency == "INR" && !ifscRE.MatchString(p.IFSC)) {
		return "", invalid("Enter valid bank and IFSC details.")
	}
	if id != "" {
		if existing == nil {
			return "", notFound("Employee not found.")
		}
		*existing = p
		return id, nil
	}
	highest := 0
	for _, e := range s.People {
		if n, err := strconv.Atoi(strings.TrimPrefix(e.ID, "IZ")); err == nil {
			highest = max(highest, n)
		}
	}
	p.ID = fmt.Sprintf("IZ%03d", highest+1)
	// Staff who already work here keep their date; pay is prorated in the month of joining.
	if p.Joined == "" {
		p.Joined = actor.Now.UTC().Format(time.DateOnly)
	}
	p.Name, p.Status, p.Onboarding = strings.TrimSpace(p.Name), "Active", []string{}
	s.People = append(s.People, p)
	return "", nil
}

func employeeBulk(source *State, payload []byte, actor Actor) (*State, error) {
	var p struct {
		Rows []json.RawMessage `json:"rows"`
	}
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	if len(p.Rows) == 0 {
		return nil, invalid("Provide a non-empty employee array.")
	}
	if len(p.Rows) > 1000 {
		return nil, invalid("Import at most 1000 employees at a time.")
	}
	next := source.Clone()
	for _, row := range p.Rows {
		target, err := employeeSave(next, row, actor)
		if err != nil {
			return nil, err
		}
		next.record("employee.save", target, actor)
	}
	return next, nil
}

type idPayload struct {
	ID string `json:"id"`
}

func employeeExit(s *State, payload []byte, actor Actor) (string, error) {
	var p idPayload
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	if err := text("id", &p.ID); err != nil {
		return "", err
	}
	if s.locked() {
		return "", errLocked
	}
	e := s.person(p.ID)
	if e == nil {
		return "", notFound("Employee not found.")
	}
	if e.Status != "Active" {
		return "", invalid("Exit is already in progress.")
	}
	for _, row := range s.POS.Shifts {
		if row.EmployeeID == e.ID && !row.Approved && shiftPeriod(row.Date, s.Run.Month) {
			return "", invalid("Review employee attendance before initiating final settlement.")
		}
	}
	e.Status = "On Notice"
	amounts, ok := s.cyclePay(*e)
	if !ok {
		return "", invalid("This employee has no pay in the current cycle.")
	}
	s.Requests = append([]Request{{
		ID: "FN-" + actor.millis(), EmployeeID: e.ID, Kind: "Exit settlement", Title: "Full & final settlement",
		// Approved expenses are added when it is paid.
		Amount: math.Floor(amounts.Net - amounts.Expenses + s.settlementExtras(*e) + 0.5), Status: "Pending", History: []string{"Exit initiated"},
	}}, s.Requests...)
	return p.ID, nil
}

func employeeOnboard(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		ID   string `json:"id"`
		Task string `json:"task"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	if err := text("id", &p.ID); err != nil {
		return "", err
	}
	if !slices.Contains(onboardings, p.Task) {
		return "", invalid("Unknown onboarding task.")
	}
	e := s.person(p.ID)
	if e == nil {
		return "", notFound("Employee not found.")
	}
	if !slices.Contains(e.Onboarding, p.Task) {
		e.Onboarding = append(e.Onboarding, p.Task)
	}
	return p.ID, nil
}

// payroll

func payrollAdjust(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		ID     string          `json:"id"`
		Values json.RawMessage `json:"values"`
	}
	if err := decode(payload, &p, "values"); err != nil {
		return "", err
	}
	if err := text("id", &p.ID); err != nil {
		return "", err
	}
	if s.locked() {
		return "", invalid("Approved payroll inputs are locked.")
	}
	e := s.person(p.ID)
	if e == nil || e.Status == "Exited" {
		return "", invalid("Active payroll employee not found.")
	}
	// Decoding onto the stored values changes only the inputs that were sent.
	a := s.Run.Adjustments[p.ID]
	if err := decode(p.Values, &a); err != nil {
		return "", err
	}
	if min(a.Bonus, a.Arrears, a.Overtime, a.Commission, a.Deduction, a.LOPDays) < 0 {
		return "", invalid("Payroll inputs must be non-negative numbers.")
	}
	if a.LOPDays > 30 {
		return "", invalid("Loss-of-pay days cannot exceed 30.")
	}
	if s.payWith(*e, a).Net < 0 {
		return "", invalid("Deductions cannot exceed net earnings.")
	}
	s.Run.Adjustments[p.ID] = a
	return p.ID, nil
}

func blocksPayroll(r Request) bool {
	return r.Status == "Pending" && slices.Contains([]string{"Salary Change", "Exit settlement", "Leave Settlement"}, r.Kind)
}

func payrollAdvance(s *State, payload []byte, actor Actor) (string, error) {
	var p struct {
		Confirm bool `json:"confirm"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	if s.Run.Paid {
		return "", invalid("This payroll has already been disbursed.")
	}
	if s.Run.Queued != nil {
		return "", invalid("This payroll is being processed.")
	}
	switch s.Run.Stage {
	case 0:
		if slices.ContainsFunc(s.People, func(e Person) bool {
			return e.Status != "Exited" && (e.Bank == "" || e.PAN == "" || e.CTC <= 0)
		}) {
			return "", invalid("Complete employee bank, PAN and salary details first.")
		}
	case 2:
		if slices.ContainsFunc(s.Requests, blocksPayroll) {
			return "", invalid("Resolve pending salary and settlement approvals first.")
		}
		if slices.ContainsFunc(s.POS.Shifts, func(r Shift) bool { return !r.Approved && shiftPeriod(r.Date, s.Run.Month) }) {
			return "", invalid("Review pending POS shifts before locking payroll.")
		}
	case 3:
		if !p.Confirm {
			return "", invalid("Confirm approval before proceeding.")
		}
	}
	// Someone added from POS after the run started has no bank details yet.
	if s.Run.Stage == 4 && slices.ContainsFunc(s.cyclePeople(), func(e Person) bool {
		return e.Bank == "" || e.PAN == ""
	}) {
		return "", invalid("Complete employee bank, PAN and salary details first.")
	}
	if s.Run.Stage != 4 {
		s.Run.Stage++
		return "", nil
	}
	if !p.Confirm {
		return "", invalid("Confirm the simulated bank transfer.")
	}
	recipients := map[string]Amounts{}
	for _, e := range s.cyclePeople() {
		recipients[e.ID], _ = s.cyclePay(e)
	}
	s.Run.Snapshots, s.Run.Paid, s.Run.PaidAt, s.Run.Queued = &recipients, true, actor.stamp(), nil
	s.recoverLoans(recipients)
	s.fileAmounts(recipients)
	s.Runs = append([]Run{s.Run}, s.Runs...)
	for i := range s.Requests {
		r := &s.Requests[i]
		if _, paid := recipients[r.EmployeeID]; !paid || r.Status != "Approved" {
			continue
		}
		switch r.Kind {
		case "Expense":
			r.Status = "Reimbursed"
		case "Exit settlement":
			r.Status = "Paid"
		}
	}
	return "", nil
}

func payrollNew(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		Month string `json:"month"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	if !s.Run.Paid {
		return "", invalid("Finish the current cycle first.")
	}
	p.Month = strings.TrimSpace(p.Month)
	if p.Month == "" || slices.ContainsFunc(s.Runs, func(r Run) bool { return r.Month == p.Month }) {
		return "", invalid("Select a new payroll month.")
	}
	s.Run = Run{Month: p.Month, Adjustments: map[string]Adjustment{}}
	return "", nil
}

// requests

func requestSubmit(s *State, payload []byte, actor Actor) (string, error) {
	var p struct {
		Kind       string   `json:"kind"`
		Title      string   `json:"title"`
		EmployeeID string   `json:"employeeId"`
		Amount     float64  `json:"amount"`
		From       string   `json:"from"`
		To         string   `json:"to"`
		LeaveType  string   `json:"leaveType"`
		Receipt    string   `json:"receipt"`
		Category   string   `json:"category"`
		NewCTC     *float64 `json:"newCtc"`
		Message    string   `json:"message"`
		Date       string   `json:"date"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	for _, v := range []*string{&p.Title, &p.EmployeeID, &p.From, &p.To, &p.Receipt, &p.Category, &p.Date} {
		*v = strings.TrimSpace(*v)
	}
	if p.Title == "" {
		return "", invalid("Enter a description.")
	}
	if p.Amount < 0 || (p.NewCTC != nil && *p.NewCTC <= 0) {
		return "", invalid("Amounts must be positive.")
	}
	if p.EmployeeID != "" && s.person(p.EmployeeID) == nil {
		return "", notFound("Employee not found.")
	}
	if p.Kind == "Leave" && p.EmployeeID != "" && p.EmployeeID != actor.Employee {
		return "", invalid("You can only submit leave for yourself.")
	}
	if p.Date != "" {
		if _, err := leaveDays(p.Date, p.Date, nil); err != nil {
			return "", err
		}
	}
	prefix := map[string]string{"Expense": "EX", "Leave": "LV", "Support": "TK", "Salary Change": "AP"}[p.Kind]
	if prefix == "" {
		return "", invalid("Unknown request type.")
	}
	var days *float64
	switch p.Kind {
	case "Expense":
		if !(p.Amount > 0) {
			return "", invalid("Expense amount must be positive.")
		}
		if p.Receipt == "" {
			return "", invalid("Attach a receipt before submitting.")
		}
	case "Leave":
		who := s.person(actor.Employee)
		if who == nil {
			return "", notFound("Employee not found.")
		}
		rules := s.rulesFor(countryOf(who.Currency), s.Run.Month)
		if _, ok := rules.Leave[p.LeaveType]; !ok && p.LeaveType != Unpaid {
			return "", invalid("Choose a valid leave type.")
		}
		n, err := leaveDays(p.From, p.To, rules.Holidays)
		if err != nil {
			return "", err
		}
		if n == 0 {
			return "", invalid("Those dates are public holidays.")
		}
		if p.LeaveType != Unpaid && n > s.leaveBalance(p.LeaveType, actor.Employee, s.leaveYear(p.From)) {
			return "", invalid("Not enough leave balance.")
		}
		if slices.ContainsFunc(s.Requests, func(r Request) bool {
			return r.Kind == "Leave" && r.EmployeeID == actor.Employee && open(r) &&
				r.From != "" && r.To != "" && r.From <= p.To && r.To >= p.From
		}) {
			return "", invalid("These dates overlap an existing leave request.")
		}
		days = &n
	case "Salary Change":
		if p.NewCTC == nil {
			return "", invalid("Enter a positive revised salary.")
		}
	}
	status := "Pending"
	if p.Kind == "Support" {
		status = "Open"
	}
	employee := p.EmployeeID
	if employee == "" {
		employee = actor.Employee
	}
	s.Requests = append([]Request{{
		ID: prefix + "-" + uuid(), EmployeeID: employee, Kind: p.Kind, Title: p.Title, Amount: p.Amount,
		Status: status, History: []string{"Submitted"}, From: p.From, To: p.To, Days: days, LeaveType: p.LeaveType,
		Receipt: p.Receipt, Date: p.Date, Category: p.Category, NewCTC: p.NewCTC, Message: p.Message,
	}}, s.Requests...)
	return "", nil
}

func uuid() string {
	var b [16]byte
	rand.Read(b[:]) // never fails (crypto/rand)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (s *State) request(id *string) (*Request, error) {
	if err := text("id", id); err != nil {
		return nil, err
	}
	for i := range s.Requests {
		if s.Requests[i].ID == *id {
			return &s.Requests[i], nil
		}
	}
	return nil, notFound("Request not found.")
}

func requestDecide(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		ID     string `json:"id"`
		Reject bool   `json:"reject"`
		Reason string `json:"reason"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	r, err := s.request(&p.ID)
	if err != nil {
		return "", err
	}
	if s.locked() && slices.Contains([]string{"Salary Change", "Exit settlement", "Leave Settlement", "Expense"}, r.Kind) {
		return "", errLocked
	}
	if r.Status != "Pending" {
		return "", invalid("This request has already been processed.")
	}
	if p.Reject {
		if strings.TrimSpace(p.Reason) == "" {
			return "", invalid("Add a reason for rejection.")
		}
		r.Status = "Rejected"
		r.History = append(r.History, "Rejected: "+p.Reason)
		return p.ID, nil
	}
	if r.Level >= len(s.Settings.Levels) {
		return "", invalid("This request has no approval level left.")
	}
	r.History = append(r.History, "Approved by "+s.Settings.Levels[r.Level])
	r.Level++
	if r.Level < len(s.Settings.Levels) {
		return p.ID, nil
	}
	r.Status = "Approved"
	if e := s.person(r.EmployeeID); e != nil {
		if r.NewCTC != nil {
			e.CTC = *r.NewCTC
		}
		if r.Kind == "Exit settlement" {
			e.Status = "Exited"
		}
	}
	if r.Kind == "Salary Change" && r.Amount != 0 {
		a := s.Run.Adjustments[r.EmployeeID]
		a.Arrears += r.Amount
		s.Run.Adjustments[r.EmployeeID] = a
	}
	return p.ID, nil
}

func requestCancel(s *State, payload []byte, _ Actor) (string, error) {
	var p idPayload
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	r, err := s.request(&p.ID)
	if err != nil {
		return "", err
	}
	if r.Status != "Pending" {
		return "", invalid("Only pending requests can be cancelled.")
	}
	r.Status = "Cancelled"
	r.History = append(r.History, "Cancelled by employee")
	return p.ID, nil
}

func supportReply(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		ID      string `json:"id"`
		Message string `json:"message"`
		Resolve bool   `json:"resolve"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	r, err := s.request(&p.ID)
	if err != nil {
		return "", err
	}
	if r.Kind != "Support" {
		return "", notFound("Support ticket not found.")
	}
	if r.Status == "Resolved" {
		return "", invalid("This ticket is already resolved.")
	}
	if err := text("message", &p.Message); err != nil {
		return "", invalid("Write a reply.")
	}
	r.Replies = append(r.Replies, p.Message)
	r.Status = "In progress"
	if p.Resolve {
		r.Status = "Resolved"
	}
	return p.ID, nil
}

// profile and tax

func profileSave(s *State, payload []byte, actor Actor) (string, error) {
	if s.locked() {
		return "", errLocked
	}
	var p map[string]string
	if err := decode(payload, &p, profileKeys...); err != nil {
		return "", err
	}
	if strings.TrimSpace(p["Name"]) == "" || !emailRE.MatchString(p["Email"]) {
		return "", invalid("Name and a valid email are required.")
	}
	e := s.person(actor.Employee)
	if e == nil {
		return "", notFound("Employee not found.")
	}
	indian := e.Currency == "INR"
	if (indian && !panRE.MatchString(p["PAN"])) || !bankRE.MatchString(p["Bank account"]) || (indian && !ifscRE.MatchString(p["IFSC"])) {
		return "", invalid("Enter valid PAN, bank account and IFSC details.")
	}
	if actor.Employee == DefaultEmployee {
		s.Profile = p
	} else {
		s.EmployeeProfiles[actor.Employee] = p
	}
	e.Name, e.Email, e.PAN, e.Bank, e.IFSC = p["Name"], p["Email"], p["PAN"], p["Bank account"], p["IFSC"]
	return "", nil
}

func taxSave(s *State, payload []byte, actor Actor) (string, error) {
	var p map[string]Declaration
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	for key := range declarationLimits {
		if _, ok := p[key]; !ok {
			return "", invalid(key + ": required")
		}
	}
	for key, item := range p {
		if item.Amount < 0 {
			return "", invalid(key + " must be a non-negative number.")
		}
		if item.Amount > declarationLimits[key] {
			return "", invalid(key + " exceeds the demo declaration limit.")
		}
	}
	if s.person(actor.Employee) == nil {
		return "", notFound("Employee not found.")
	}
	if actor.Employee == DefaultEmployee {
		s.Declarations = p
	} else {
		s.EmployeeDeclarations[actor.Employee] = p
	}
	return "", nil
}

// loans and recoveries

func loanSave(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		ID         string  `json:"id"`
		EmployeeID string  `json:"employeeId"`
		Title      string  `json:"title"`
		Monthly    float64 `json:"monthly"`
		Balance    float64 `json:"balance"`
	}
	if err := decode(payload, &p, "employeeId", "title", "monthly", "balance"); err != nil {
		return "", err
	}
	if s.locked() {
		return "", errLocked
	}
	p.ID, p.Title = strings.TrimSpace(p.ID), strings.TrimSpace(p.Title)
	if p.Title == "" || p.Monthly < 0 || p.Balance < 0 {
		return "", invalid("Enter a description and non-negative amounts.")
	}
	if s.person(p.EmployeeID) == nil {
		return "", notFound("Employee not found.")
	}
	loan := Loan{p.ID, p.EmployeeID, p.Title, p.Monthly, p.Balance}
	if p.ID == "" {
		loan.ID = "LN-" + uuid()
		s.Loans = append(s.Loans, loan)
		return "", nil
	}
	i := slices.IndexFunc(s.Loans, func(l Loan) bool { return l.ID == p.ID })
	if i < 0 || s.Loans[i].EmployeeID != p.EmployeeID {
		return "", notFound("Loan not found.")
	}
	s.Loans[i] = loan
	return p.ID, nil
}

// recoverLoans takes what a paid cycle recovered off each balance.
func (s *State) recoverLoans(paid map[string]Amounts) {
	for i := range s.Loans {
		for _, line := range paid[s.Loans[i].EmployeeID].Lines {
			if line.ID == s.Loans[i].ID {
				s.Loans[i].Balance = math.Max(0, s.Loans[i].Balance-line.Employee)
			}
		}
	}
}

// fileAmounts sets what the returns of each state owe for a paid Indian cycle.
func (s *State) fileAmounts(paid map[string]Amounts) {
	for i := range s.Filings {
		f := &s.Filings[i]
		if f.Status == "Filed" {
			continue
		}
		total := 0.0
		for _, p := range s.People {
			a, ok := paid[p.ID]
			if !ok || p.Currency != "INR" || p.State != f.State {
				continue
			}
			both := func(id string) float64 {
				for _, line := range a.Lines {
					if line.ID == id {
						return line.Employee + line.Employer
					}
				}
				return 0
			}
			total += map[string]float64{"Provident Fund (PF)": both("pf"), "ESI": both("esi"), "TDS (Form 24Q)": a.TDS, "Professional Tax": a.PT}[f.Name]
		}
		f.Amount = math.Floor(total + 0.5)
	}
}

func taxRegime(s *State, payload []byte, actor Actor) (string, error) {
	var p struct {
		Regime string `json:"regime"`
	}
	if err := decode(payload, &p, "regime"); err != nil {
		return "", err
	}
	if s.locked() {
		return "", errLocked
	}
	e := s.person(actor.Employee)
	if e == nil {
		return "", notFound("Employee not found.")
	}
	if _, ok := s.rulesFor(countryOf(e.Currency), "").IncomeTax.Regimes[p.Regime]; !ok {
		return "", invalid("Unknown tax regime.")
	}
	e.TaxRegime = p.Regime
	return "", nil
}

// country rules

func rulesSave(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		Country string       `json:"country"`
		Rules   CountryRules `json:"rules"`
	}
	if err := decode(payload, &p, "country", "rules"); err != nil {
		return "", err
	}
	if s.locked() && !s.Run.Paid {
		return "", errLocked
	}
	if !slices.Contains(countries, p.Country) {
		return "", invalid("Unsupported country.")
	}
	p.Rules.Country, p.Rules.Currency = p.Country, countryCurrency[p.Country]
	if err := p.Rules.check(); err != nil {
		return "", invalid(err.Error())
	}
	if s.Rules == nil {
		s.Rules = map[string]CountryRules{}
	}
	s.Rules[p.Country] = p.Rules
	return p.Country, nil
}

func rulesReset(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		Country string `json:"country"`
	}
	if err := decode(payload, &p, "country"); err != nil {
		return "", err
	}
	if s.locked() && !s.Run.Paid {
		return "", errLocked
	}
	delete(s.Rules, p.Country)
	return p.Country, nil
}

// compliance, settings, integrations

func filingSubmit(s *State, payload []byte, actor Actor) (string, error) {
	var p struct {
		Name  string `json:"name"`
		State string `json:"state"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	p.Name, p.State = strings.TrimSpace(p.Name), strings.TrimSpace(p.State)
	i := slices.IndexFunc(s.Filings, func(f Filing) bool { return f.Name == p.Name && f.State == p.State })
	if i < 0 {
		return "", notFound("Filing not found.")
	}
	if s.Filings[i].Status == "Filed" {
		return "", invalid("Already filed.")
	}
	s.Filings[i].Status, s.Filings[i].Reference = "Filed", "MOCK-"+actor.millis()
	return "", nil
}

func filingState(s *State, payload []byte, _ Actor) (string, error) {
	var p struct {
		State string `json:"state"`
	}
	if err := decode(payload, &p); err != nil {
		return "", err
	}
	if !slices.Contains(taxStates, p.State) {
		return "", invalid("Unsupported state.")
	}
	if slices.ContainsFunc(s.Filings, func(f Filing) bool { return f.State == p.State }) {
		return "", nil
	}
	// The returns due the month after the current payroll month. Amounts are not calculated.
	month, err := time.Parse("January 2006", s.Run.Month)
	if err != nil {
		return "", invalid("The payroll month is not valid.")
	}
	due := month.AddDate(0, 1, 0).Format("Jan 2006")
	for _, f := range [][2]string{{"Provident Fund (PF)", "15"}, {"ESI", "15"}, {"TDS (Form 24Q)", "07"}, {"Professional Tax", "20"}} {
		s.Filings = append(s.Filings, Filing{Name: f[0], Due: f[1] + " " + due, Status: "Pending", State: p.State})
	}
	return "", nil
}

func settingsSave(s *State, payload []byte, _ Actor) (string, error) {
	// Decoding onto the current settings changes only the fields that were sent.
	next := s.Settings
	next.Levels = nil
	if err := decode(payload, &next); err != nil {
		return "", err
	}
	if next.Levels == nil {
		next.Levels = s.Settings.Levels
	} else {
		if !slices.Equal(next.Levels, s.Settings.Levels) &&
			slices.ContainsFunc(s.Requests, func(r Request) bool { return r.Status == "Pending" && r.Level > 0 }) {
			return "", invalid("Resolve in-flight approvals before changing workflow order.")
		}
		unique := slices.Clone(next.Levels)
		slices.Sort(unique)
		if len(next.Levels) < 1 || len(slices.Compact(unique)) != len(next.Levels) {
			return "", invalid("Approval levels must be unique.")
		}
	}
	s.Settings = next
	return "", nil
}

func (s *State) integration(payload []byte) (*Integration, error) {
	var p struct {
		Name string `json:"name"`
	}
	if err := decode(payload, &p); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(p.Name)
	for i := range s.Integrations {
		if s.Integrations[i].Name == name {
			return &s.Integrations[i], nil
		}
	}
	return nil, notFound("Integration not found.")
}

func integrationToggle(s *State, payload []byte, _ Actor) (string, error) {
	i, err := s.integration(payload)
	if err != nil {
		return "", err
	}
	i.Connected = !i.Connected
	return "", nil
}

func integrationSync(s *State, payload []byte, actor Actor) (string, error) {
	i, err := s.integration(payload)
	if err != nil {
		return "", err
	}
	if !i.Connected {
		return "", invalid("Connect this integration first.")
	}
	i.SyncedAt = actor.stamp()
	return "", nil
}

func notificationsRead(s *State, payload []byte, _ Actor) (string, error) {
	if err := decode(payload, &struct{}{}); err != nil {
		return "", err
	}
	for i := range s.Notifications {
		s.Notifications[i].Read = true
	}
	return "", nil
}

var errBackup = invalid("Invalid IndyzPay backup. Select a complete workspace backup.")

func backupRestore(payload []byte, actor Actor) (*State, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(payload, &keys); err != nil {
		return nil, errBackup
	}
	for _, k := range []string{"people", "requests", "run", "runs", "filings", "profile", "declarations", "audit", "settings", "integrations", "notifications"} {
		if raw, ok := keys[k]; !ok || string(raw) == "null" {
			return nil, errBackup
		}
	}
	s := &State{}
	if err := json.Unmarshal(payload, s); err != nil {
		return nil, errBackup
	}
	// Backups made before these sections existed load with their defaults.
	if _, ok := keys["organization"]; !ok {
		s.Organization = Organization{Units: []OrgUnit{}}
	}
	s.normalize()
	s.dropDefaultRules()
	if err := s.Validate(); err != nil {
		return nil, errBackup
	}
	s.Audit = append([]Audit{{ID: "AUD-" + actor.millis(), At: actor.stamp(), Actor: actor.User, Action: "Backup restored"}}, s.Audit...)
	return s, nil
}
