package workspace

// Events other services publish (employees added and attendance recorded in POS). Each is stored in the
// workspace first and then applied once: one that cannot be applied yet (a locked payroll, an employee who
// is not in payroll) waits and is tried again whenever the workspace changes.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the service image has no zone files
)

const (
	EmployeeCreated    = "employee.created"
	AttendanceRecorded = "attendance.recorded"
	LeaveRecorded      = "leave.recorded"
	PayRecorded        = "pay.recorded"
)

// Event is the message published on the hr.events exchange. pos.api-svc (internal/platform/hrevents)
// writes it: change both together.
type Event struct {
	ID       string          `json:"eventId"`
	Type     string          `json:"type"`
	Version  int             `json:"version"`
	TenantID string          `json:"tenantId"`
	Data     json.RawMessage `json:"data"`
}

// InboxItem is an event that has not been applied: waiting, or rejected with the reason.
type InboxItem struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Summary string          `json:"summary"`
	Status  string          `json:"status"`
	Reason  string          `json:"reason"`
	At      string          `json:"at"`
	Data    json.RawMessage `json:"data,omitempty"`
}

const (
	maxWaiting  = 500
	maxRejected = 50
	maxReceived = 2000
	// Longer sessions are recorded but left for HR to approve: a till left open is not overtime.
	autoApproveHours = 12
	standardDay      = 8
)

// ErrInboxFull leaves the message on the broker until HR clears the backlog.
var ErrInboxFull = errors.New("too many events are waiting")

type waiting string

func (w waiting) Error() string { return string(w) }

// Location dates attendance; the worker sets it from PAYROLL_TIMEZONE.
var Location, _ = time.LoadLocation("Asia/Kolkata")

// source identifies the person an event is about, and who sent it.
type source struct {
	ExternalID string `json:"posStaffId"`
	Email      string `json:"email"`
	Name       string `json:"name"`
	By         string `json:"by"`
}

func (s *State) find(who source) *Person {
	for i := range s.People {
		p := &s.People[i]
		if who.Email != "" && strings.EqualFold(p.Email, who.Email) ||
			who.ExternalID != "" && p.POSStaffID == who.ExternalID {
			return p
		}
	}
	return nil
}

// Receive stores an event and applies what it can. It returns nil when the event was already received.
func (s *State) Receive(ev Event, now time.Time) (*State, error) {
	if ev.ID == "" || ev.Type == "" || len(ev.ID) > 80 {
		return nil, errors.New("event without an id and type")
	}
	if slices.Contains(s.Received, ev.ID) || slices.ContainsFunc(s.Inbox, func(i InboxItem) bool { return i.ID == ev.ID }) {
		return nil, nil
	}
	held := 0
	for _, i := range s.Inbox {
		if i.Status == "waiting" {
			held++
		}
	}
	if held >= maxWaiting {
		return nil, ErrInboxFull
	}
	var who source
	if err := json.Unmarshal(ev.Data, &who); err != nil {
		return nil, fmt.Errorf("event data: %w", err)
	}
	name := who.Name
	if name == "" {
		name = who.Email
	}
	next := s.Clone()
	next.Inbox = append(next.Inbox, InboxItem{ID: ev.ID, Type: ev.Type, Summary: clipText(name, 80), Status: "waiting",
		At: now.UTC().Format(time.RFC3339), Data: ev.Data})
	applied, _ := next.ApplyInbox(now)
	return applied, nil
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// ApplyInbox tries every waiting event, in the order received, and reports whether anything changed.
func (s *State) ApplyInbox(now time.Time) (*State, bool) {
	actor := Actor{User: workerUser, Now: now}
	state := s.Clone()
	changed := false
	items := state.Inbox
	left := []InboxItem{}
	for _, item := range items {
		if item.Status != "waiting" {
			left = append(left, item)
			continue
		}
		// A failed handler may have half-changed its copy, which is then dropped.
		next := state.Clone()
		err := next.applyEvent(item)
		var wait waiting
		switch {
		case err == nil:
			next.record("inbox."+item.Type, item.Summary, actor)
			state = next
			state.Received = append(state.Received, item.ID)
			changed = true
		case errors.As(err, &wait):
			changed = changed || item.Reason != wait.Error()
			item.Reason = wait.Error()
			left = append(left, item)
		default:
			item.Status, item.Reason, item.Data = "rejected", err.Error(), nil
			state.Received = append(state.Received, item.ID)
			left = append(left, item)
			changed = true
		}
	}
	rejected := 0
	for i := len(left) - 1; i >= 0; i-- {
		if left[i].Status == "rejected" {
			if rejected++; rejected > maxRejected {
				left = slices.Delete(left, i, i+1)
			}
		}
	}
	state.Inbox = left
	if n := len(state.Received) - maxReceived; n > 0 {
		state.Received = state.Received[n:]
	}
	return state, changed
}

func (s *State) applyEvent(item InboxItem) error {
	var who source
	if err := json.Unmarshal(item.Data, &who); err != nil {
		return invalid("The event cannot be read.")
	}
	if item.Type == EmployeeCreated {
		return s.addFromEvent(item, who)
	}
	p := s.find(who)
	if p == nil {
		return waiting("No payroll employee has this email yet.")
	}
	if p.Status == "Exited" {
		return invalid("This employee has left.")
	}
	if p.POSStaffID == "" && who.ExternalID != "" {
		p.POSStaffID = who.ExternalID
	}
	// Nor approve their own leave.
	if item.Type == LeaveRecorded && who.By != "" && strings.EqualFold(who.By, p.Email) {
		return invalid("Your own leave is requested in payroll.")
	}
	switch item.Type {
	case AttendanceRecorded:
		return s.addAttendance(item, p)
	case LeaveRecorded:
		return s.addLeave(item, p)
	case PayRecorded:
		// Nobody pays themselves, wherever they enter it.
		if who.By != "" && (strings.EqualFold(who.By, p.Email) || who.By == p.POSStaffID) {
			return invalid("Pay items cannot be recorded by the person they pay.")
		}
		return s.addPayItem(item, p)
	}
	return invalid("Unknown event type.")
}

// month is how the month of a date relates to the payroll month: -1 before, 0 in it, 1 after.
func (s *State) month(date time.Time) int {
	start, ok := periodStart(s.Run.Month)
	if !ok {
		return 0
	}
	return cmpInt(date.Year()*12+int(date.Month()), start.Year()*12+int(start.Month()))
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// open reports whether an input dated date can change the current payroll.
func (s *State) open(date time.Time) error {
	switch m := s.month(date); {
	case m > 0:
		return nil // it is read when its month is processed
	case m == 0 && (s.Run.Paid || s.locked() || s.Run.Queued != nil):
		if s.Run.Paid {
			return invalid("That month is already paid; add the difference as arrears.")
		}
		return waiting("The payroll of that month is locked.")
	case m < 0:
		return invalid("That month has passed; add the difference as arrears.")
	}
	return nil
}

func (s *State) addFromEvent(item InboxItem, who source) error {
	var d struct {
		Role     string  `json:"role"`
		Dept     string  `json:"dept"`
		CTC      float64 `json:"ctc"`
		Currency string  `json:"currency"`
		State    string  `json:"state"`
		Joined   string  `json:"joined"`
	}
	if err := json.Unmarshal(item.Data, &d); err != nil {
		return invalid("The event cannot be read.")
	}
	if p := s.find(who); p != nil {
		if p.POSStaffID == "" {
			p.POSStaffID = who.ExternalID
		}
		return nil // already an employee
	}
	if strings.TrimSpace(who.Name) == "" || strings.TrimSpace(d.Role) == "" || !(d.CTC > 0) || d.CTC > 1e12 ||
		!emailRE.MatchString(who.Email) || !slices.Contains(currencies, d.Currency) {
		return invalid("Name, email, role, currency and a positive annual salary are required.")
	}
	if _, err := time.Parse(time.DateOnly, d.Joined); err != nil {
		return invalid("The joining date must be YYYY-MM-DD.")
	}
	if s.locked() && !s.Run.Paid {
		return waiting("Payroll is locked.")
	}
	highest := 0
	for _, e := range s.People {
		if n, err := strconv.Atoi(strings.TrimPrefix(e.ID, "IZ")); err == nil {
			highest = max(highest, n)
		}
	}
	// PAN and bank details are not sent through the broker: HR adds them, and payroll cannot be paid until then.
	s.People = append(s.People, Person{ID: fmt.Sprintf("IZ%03d", highest+1), Name: clipText(strings.TrimSpace(who.Name), 120),
		Dept: clipText(strings.TrimSpace(d.Dept), 80), Role: clipText(strings.TrimSpace(d.Role), 80), CTC: d.CTC, Status: "Active",
		Joined: d.Joined, Currency: d.Currency, Email: who.Email, State: clipText(d.State, 80), POSStaffID: who.ExternalID,
		Onboarding: []string{}})
	s.normalize()
	return nil
}

func (s *State) storeFor(code, name string) (string, error) {
	if code == "" {
		code = name
	}
	code = strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToUpper(code))
	if len(code) > 16 {
		code = code[:16]
	}
	if len(code) < 2 {
		code = "POS"
	}
	for _, b := range s.POS.Branches {
		if strings.EqualFold(b.Code, code) || name != "" && strings.EqualFold(b.Name, name) {
			return b.ID, nil
		}
	}
	if !codeRE.MatchString(code) {
		return "", invalid("The store code is not usable.")
	}
	if name == "" {
		name = code
	}
	id := "store-" + strings.ToLower(code)
	s.POS.Branches = append(s.POS.Branches, Branch{ID: id, Name: clipText(name, 120), Code: code, Active: true})
	return id, nil
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (s *State) addAttendance(item InboxItem, p *Person) error {
	var d struct {
		ShiftID    string    `json:"shiftId"`
		BranchCode string    `json:"branchCode"`
		BranchName string    `json:"branchName"`
		OpenedAt   time.Time `json:"openedAt"`
		ClosedAt   time.Time `json:"closedAt"`
		By         string    `json:"by"`
	}
	if err := json.Unmarshal(item.Data, &d); err != nil || d.ShiftID == "" {
		return invalid("The event cannot be read.")
	}
	hours := math.Round(d.ClosedAt.Sub(d.OpenedAt).Hours()*100) / 100
	if d.OpenedAt.IsZero() || hours <= 0 || hours > 24 {
		return invalid("A shift must be between 0 and 24 hours. Check that it was closed on time.")
	}
	// A till session inside a clocked day is the same time: count only what is not yet recorded.
	for _, r := range s.POS.Shifts {
		from, err1 := time.Parse(time.RFC3339, r.From)
		to, err2 := time.Parse(time.RFC3339, r.To)
		if r.EmployeeID != p.ID || err1 != nil || err2 != nil {
			continue
		}
		if overlap := earlier(to, d.ClosedAt).Sub(later(from, d.OpenedAt)).Hours(); overlap > 0 {
			hours -= overlap
		}
	}
	if hours = math.Round(hours*100) / 100; hours <= 0 {
		return nil
	}
	local := d.OpenedAt.In(Location)
	date := local.Format(time.DateOnly)
	id := "POS-" + d.ShiftID
	day := 0.0
	for _, r := range s.POS.Shifts {
		if r.ID == id {
			return nil
		}
		if r.EmployeeID == p.ID && r.Date == date {
			day += r.Hours + r.Overtime
		}
	}
	if day+hours > 24 {
		return invalid("This would be more than 24 hours in one day.")
	}
	if err := s.open(local); err != nil {
		return err
	}
	branch, err := s.storeFor(d.BranchCode, d.BranchName)
	if err != nil {
		return err
	}
	regular := math.Round(min(hours, max(0, standardDay-day))*100) / 100
	s.POS.Shifts = append(s.POS.Shifts, Shift{ID: id, EmployeeID: p.ID, BranchID: branch, Date: date, Hours: regular,
		Overtime: math.Round((hours-regular)*100) / 100,
		// Times a person typed about themselves are approved by HR.
		Approved: day+hours <= autoApproveHours && !strings.EqualFold(d.By, p.Email),
		From:     d.OpenedAt.UTC().Format(time.RFC3339), To: d.ClosedAt.UTC().Format(time.RFC3339)})
	return nil
}

func (s *State) addLeave(item InboxItem, p *Person) error {
	var d struct {
		From      string `json:"from"`
		To        string `json:"to"`
		LeaveType string `json:"leaveType"`
		Reason    string `json:"reason"`
	}
	if err := json.Unmarshal(item.Data, &d); err != nil {
		return invalid("The event cannot be read.")
	}
	rules := s.rulesFor(countryOf(p.Currency), s.Run.Month)
	if _, ok := rules.Leave[d.LeaveType]; !ok && d.LeaveType != Unpaid {
		return invalid("Unknown leave type.")
	}
	days, err := leaveDays(d.From, d.To, rules.Holidays)
	if err != nil {
		return err
	}
	if days == 0 {
		return invalid("Those dates are public holidays.")
	}
	for _, r := range s.Requests {
		if r.EmployeeID == p.ID && r.Kind == "Leave" && (r.Status == "Pending" || r.Status == "Approved") && r.From <= d.To && r.To >= d.From {
			return invalid("Leave is already recorded on these dates.")
		}
	}
	from, _ := time.Parse(time.DateOnly, d.From)
	if d.LeaveType == Unpaid {
		if err := s.open(from); err != nil {
			return err
		}
	} else if days > s.leaveBalance(d.LeaveType, p.ID, from.Year()) {
		return invalid("Not enough leave balance; record it as unpaid.")
	}
	title := strings.TrimSpace(d.Reason)
	if title == "" {
		title = d.LeaveType + " leave"
	}
	s.Requests = append([]Request{{ID: "EXT-" + item.ID, EmployeeID: p.ID, Kind: "Leave", LeaveType: d.LeaveType,
		Title: clipText(title, 200), Status: "Approved", History: []string{"Recorded in POS"}, From: d.From, To: d.To, Days: &days}}, s.Requests...)
	return nil
}

func (s *State) addPayItem(item InboxItem, p *Person) error {
	var d struct {
		Kind   string  `json:"kind"`
		Amount float64 `json:"amount"`
		Date   string  `json:"date"`
	}
	if err := json.Unmarshal(item.Data, &d); err != nil {
		return invalid("The event cannot be read.")
	}
	date, err := time.Parse(time.DateOnly, d.Date)
	if err != nil || !(d.Amount > 0) || d.Amount > 1e9 {
		return invalid("A positive amount and a date are required.")
	}
	// Money for an earlier month goes into the open one; a future month waits for it.
	if s.month(date) > 0 || s.Run.Paid || s.locked() || s.Run.Queued != nil {
		return waiting("Waiting for an open payroll of that month.")
	}
	a, ok := s.Run.Adjustments[p.ID]
	if !ok {
		a = Adjustment{}
	}
	switch d.Kind {
	case "bonus":
		a.Bonus += d.Amount
	case "commission":
		a.Commission += d.Amount
	case "arrears":
		a.Arrears += d.Amount
	case "overtime":
		a.Overtime += d.Amount
	case "deduction":
		a.Deduction += d.Amount
	default:
		return invalid("Unknown pay item.")
	}
	if s.payWith(*p, a).Net < 0 {
		return invalid("The deduction is larger than the pay.")
	}
	if s.Run.Adjustments == nil {
		s.Run.Adjustments = map[string]Adjustment{}
	}
	s.Run.Adjustments[p.ID] = a
	return nil
}
