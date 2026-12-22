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

var profileKeys = []string{"Name", "Email", "PAN", "Bank account", "IFSC", "Address", "Emergency contact"}

var leaveAllowance = map[string]float64{"Annual": 15, "Sick": 8, "Casual": 6}

// pay calculates one month. The formulas are illustrative: not tax advice or a certified payroll engine.
func pay(p Person, a Adjustment, requests []Request) Amounts {
	monthly := p.CTC / 12
	out := Amounts{Basic: monthly * 0.5, HRA: monthly * 0.2, Special: monthly * 0.3}
	out.Overtime = monthly / 176 * 1.5 * a.Overtime
	out.Gross = monthly + a.Bonus + a.Arrears + a.Commission + out.Overtime
	if p.Currency == "INR" {
		out.PF = math.Min(out.Basic*0.12, 1800)
		if out.Gross <= 21000 {
			out.ESI = out.Gross * 0.0075
		}
		switch p.State {
		case "Delhi":
		case "Tamil Nadu":
			out.PT = 208
		default:
			out.PT = 200
		}
	}
	out.TDS = out.Gross * 0.08
	out.Deductions = out.PF + out.ESI + out.PT + out.TDS + a.Deduction
	for _, r := range requests {
		if r.EmployeeID == p.ID && r.Kind == "Expense" && r.Status == "Approved" {
			out.Expenses += r.Amount
		}
	}
	out.Net = out.Gross - out.Deductions + out.Expenses
	return out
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
		expenses := pay(p, Adjustment{}, s.Requests).Expenses
		return Amounts{Basic: amount, Gross: amount, Expenses: expenses, Net: amount + expenses}, true
	}
	a := s.Run.Adjustments[p.ID]
	a.Overtime += s.approvedOvertime(p.ID)
	return pay(p, a, s.Requests), true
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

func leaveDays(from, to string) (float64, error) {
	if from == "" || to == "" {
		return 0, invalid("Choose both leave dates.")
	}
	start, err1 := time.Parse(time.DateOnly, from)
	end, err2 := time.Parse(time.DateOnly, to)
	if err1 != nil || err2 != nil || end.Before(start) {
		return 0, invalid("End date must be on or after start date.")
	}
	return math.Round(end.Sub(start).Hours()/24) + 1, nil
}

func (s *State) leaveBalance(kind, employeeID string) float64 {
	left := leaveAllowance[kind]
	for _, r := range s.Requests {
		if r.EmployeeID == employeeID && r.Kind == "Leave" && r.LeaveType == kind && open(r) && r.Days != nil {
			left -= *r.Days
		}
	}
	return left
}

// open reports whether a leave request still reserves days.
func open(r Request) bool { return r.Status == "Pending" || r.Status == "Approved" }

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
