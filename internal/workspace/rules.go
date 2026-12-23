package workspace

import (
	"math"
	"slices"
	"time"
)

var declarationLimits = map[string]float64{
	"80C (PPF, ELSS, LIC)":   150000,
	"80D (Health insurance)": 25000,
	"HRA rent receipts":      240000,
	"80CCD(1B) NPS":          50000,
}

// declarationKeys fixes the order the declarations are summed in.
var declarationKeys = []string{"80C (PPF, ELSS, LIC)", "80D (Health insurance)", "HRA rent receipts", "80CCD(1B) NPS"}

var profileKeys = []string{"Name", "Email", "PAN", "Bank account", "IFSC", "Address", "Emergency contact"}

// Unpaid is the leave type without a balance: its days are loss of pay.
const Unpaid = "Unpaid"

// pay calculates one month under the rules of the person's country. It is illustrative: not tax advice or a
// certified payroll engine. declared is their investment declarations, for regimes that allow them.
func pay(rules Rules, p Person, a Adjustment, requests []Request, month string, loans []Loan, declared float64) Amounts {
	monthly := p.CTC / 12
	earned := monthly - monthly*a.LOPDays/30
	out := Amounts{Basic: earned * rules.Structure.Basic, HRA: earned * rules.Structure.HRA, Special: earned * rules.Structure.Special}
	out.Overtime = monthly / 176 * 1.5 * a.Overtime
	out.Gross = earned + a.Bonus + a.Arrears + a.Commission + out.Overtime
	contributions := 0.0
	add := func(line PayLine) {
		if line.Employee == 0 && line.Employer == 0 {
			return
		}
		out.Lines = append(out.Lines, line)
		contributions += line.Employee
		switch line.ID {
		case "pf":
			out.PF = line.Employee
		case "esi":
			out.ESI = line.Employee
		case "pt":
			out.PT = line.Employee
		}
	}
	for _, c := range rules.Contributions {
		employee, employer := contributionAmounts(c, out.Basic, out.Gross)
		add(PayLine{c.ID, c.Name, employee, employer})
	}
	for _, l := range rules.Levies {
		add(PayLine{ID: l.ID, Name: l.Name, Employee: levyAmount(l, p.State, month, out.Gross)})
	}
	// A twelfth of the year's tax on salary, plus all the tax on this month's variable pay (less on loss of pay).
	tax := func(salary float64) float64 { return yearTax(rules, p.TaxRegime, salary, declared) }
	out.TDS = math.Max(0, tax(p.CTC)/12+tax(p.CTC+out.Gross-monthly)-tax(p.CTC))
	// Recoveries never take pay below zero.
	left := math.Max(0, out.Gross-contributions-out.TDS-a.Deduction)
	for _, l := range loans {
		if l.EmployeeID != p.ID {
			continue
		}
		amount := math.Min(math.Min(l.Monthly, l.Balance), left)
		left -= amount
		add(PayLine{ID: l.ID, Name: l.Title, Employee: amount})
	}
	out.Deductions = contributions + out.TDS + a.Deduction
	for _, r := range requests {
		if r.EmployeeID == p.ID && r.Kind == "Expense" && r.Status == "Approved" {
			out.Expenses += r.Amount
		}
	}
	out.Net = out.Gross - out.Deductions + out.Expenses
	return out
}

// declared is the person's investment declarations, each capped at its limit.
func (s *State) declared(id string) float64 {
	d, ok := s.EmployeeDeclarations[id]
	if !ok && id == DefaultEmployee {
		d = s.Declarations
	}
	sum := 0.0
	for _, key := range declarationKeys {
		sum += math.Max(0, math.Min(d[key].Amount, declarationLimits[key]))
	}
	return sum
}

// payWith is pay for one of the workspace's people in the current month.
func (s *State) payWith(p Person, a Adjustment) Amounts {
	return pay(s.rulesFor(countryOf(p.Currency), s.Run.Month), p, a, s.Requests, s.Run.Month, s.Loans, s.declared(p.ID))
}

// lossOfPay is the days of the current month a person is not paid for: approved unpaid leave, and the days
// before they joined, on the same 30-day month as typed-in days.
func (s *State) lossOfPay(p Person) float64 {
	start, ok := periodStart(s.Run.Month)
	if !ok {
		return 0
	}
	end := start.AddDate(0, 1, -1)
	first, last := start.Format(time.DateOnly), end.Format(time.DateOnly)
	days := 0.0
	if p.Joined > first && p.Joined <= last {
		if joined, err := time.Parse(time.DateOnly, p.Joined); err == nil {
			days = float64(joined.Day()-1) * 30 / float64(end.Day())
		}
	}
	for _, r := range s.Requests {
		if r.EmployeeID != p.ID || r.Kind != "Leave" || r.LeaveType != Unpaid || r.Status != "Approved" || r.From > last || r.To < first {
			continue
		}
		if n, err := leaveDays(max(r.From, first), min(r.To, last), s.rulesFor(countryOf(p.Currency), s.Run.Month).Holidays); err == nil {
			days += n
		}
	}
	return days
}

// shiftPeriod reports whether date is a real date in the payroll month ("October 2026").
func shiftPeriod(date, month string) bool {
	t, err := time.Parse(time.DateOnly, date)
	return err == nil && t.Format("January 2006") == month
}

func (s *State) approvedOvertime(employeeID string) float64 {
	sum := 0.0
	for _, row := range s.POS.Shifts {
		if row.EmployeeID == employeeID && row.Approved && shiftPeriod(row.Date, s.Run.Month) {
			sum += row.Overtime
		}
	}
	return sum
}

// cyclePay is the pay of a person in the current cycle; false when they are not part of it.
// A completed cycle always reads its recorded amounts, including reimbursements.
func (s *State) cyclePay(p Person) (Amounts, bool) {
	if s.Run.Paid {
		if s.Run.Snapshots == nil {
			return Amounts{}, false
		}
		a, ok := (*s.Run.Snapshots)[p.ID]
		return a, ok
	}
	if p.Status == "Exited" {
		i := slices.IndexFunc(s.Requests, func(r Request) bool {
			return r.EmployeeID == p.ID && r.Kind == "Exit settlement" && r.Status == "Approved"
		})
		if i < 0 {
			return Amounts{}, false
		}
		amount := s.Requests[i].Amount
		expenses := s.payWith(p, Adjustment{}).Expenses
		return Amounts{Basic: amount, Gross: amount, Expenses: expenses, Net: amount + expenses}, true
	}
	a := s.Run.Adjustments[p.ID]
	a.Overtime += s.approvedOvertime(p.ID)
	a.LOPDays = math.Min(30, a.LOPDays+s.lossOfPay(p))
	return s.payWith(p, a), true
}

func (s *State) cyclePeople() []Person {
	out := []Person{}
	for _, p := range s.People {
		if _, ok := s.cyclePay(p); ok {
			out = append(out, p)
		}
	}
	return out
}

func (s *State) payslip(month, employeeID string) (Amounts, bool) {
	for _, run := range s.Runs {
		if run.Month == month {
			if run.Snapshots == nil {
				return Amounts{}, false
			}
			a, ok := (*run.Snapshots)[employeeID]
			return a, ok
		}
	}
	return Amounts{}, false
}

// leaveDays counts the days from one date to another, without the country's public holidays.
func leaveDays(from, to string, holidays []string) (float64, error) {
	if from == "" || to == "" {
		return 0, invalid("Choose both leave dates.")
	}
	start, err1 := time.Parse(time.DateOnly, from)
	end, err2 := time.Parse(time.DateOnly, to)
	if err1 != nil || err2 != nil || end.Before(start) {
		return 0, invalid("End date must be on or after start date.")
	}
	if end.Sub(start) > 366*24*time.Hour {
		return 0, invalid("Choose at most a year of leave.")
	}
	days := 0.0
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		if !slices.Contains(holidays, d.Format("01-02")) {
			days++
		}
	}
	return days, nil
}

// leaveYear is the calendar year of a date, else of the payroll month.
func (s *State) leaveYear(date string) int {
	if t, err := time.Parse(time.DateOnly, date); err == nil {
		return t.Year()
	}
	start, _ := periodStart(s.Run.Month)
	return start.Year()
}

// leaveBalance is what is left of a year's allowance, with the unused days carried from the year before when
// the workspace has payroll history for it.
func (s *State) leaveBalance(kind, employeeID string, year int) float64 {
	currency := "INR"
	if p := s.person(employeeID); p != nil {
		currency = p.Currency
	}
	allowance := s.rulesFor(countryOf(currency), s.Run.Month).Leave[kind]
	used := func(year int) float64 {
		sum := 0.0
		for _, r := range s.Requests {
			if r.EmployeeID == employeeID && r.Kind == "Leave" && r.LeaveType == kind && open(r) && r.Days != nil && s.leaveYear(r.From) == year {
				sum += *r.Days
			}
		}
		return sum
	}
	left := allowance.Days - used(year)
	if slices.ContainsFunc(s.Runs, func(r Run) bool { start, ok := periodStart(r.Month); return ok && start.Year() == year-1 }) {
		left += math.Max(0, math.Min(allowance.CarryForward, allowance.Days-used(year-1)))
	}
	return left
}

// open reports whether a leave request still reserves days.
func open(r Request) bool { return r.Status == "Pending" || r.Status == "Approved" }

// settlementExtras are what a leaver is owed besides the last month's pay: gratuity and unused leave.
func (s *State) settlementExtras(p Person) float64 {
	rules := s.rulesFor(countryOf(p.Currency), s.Run.Month)
	basic := p.CTC / 12 * rules.Structure.Basic
	total := 0.0
	if g := rules.Settlement.Gratuity; g != nil {
		start, ok := periodStart(s.Run.Month)
		joined, err := time.Parse(time.DateOnly, p.Joined)
		if ok && err == nil {
			years := start.AddDate(0, 1, -1).Sub(joined).Hours() / 24 / 365.25
			if years >= g.MinYears {
				total += math.Min(g.Cap, float64(basic*g.Days/g.Divisor)*math.Floor(years+0.5))
			}
		}
	}
	if e := rules.Settlement.Encashment; e != nil {
		total += float64(basic/e.Divisor) * math.Max(0, s.leaveBalance(e.Leave, p.ID, s.leaveYear("")))
	}
	return total
}

func (s *State) person(id string) *Person {
	for i := range s.People {
		if s.People[i].ID == id {
			return &s.People[i]
		}
	}
	return nil
}

func (s *State) employeeProfile(id string) map[string]string {
	if id == DefaultEmployee && s.Profile["Name"] != "" {
		return s.Profile
	}
	if p, ok := s.EmployeeProfiles[id]; ok {
		return p
	}
	p := s.person(id)
	if p == nil {
		return map[string]string{}
	}
	return map[string]string{
		"Name": p.Name, "Email": p.Email, "PAN": p.PAN, "Bank account": p.Bank,
		"IFSC": p.IFSC, "Address": p.State, "Emergency contact": "",
	}
}
