package workspace

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"regexp"
	"testing"
	"time"
)

type memory struct {
	s        *State
	revision int64
}

func (m *memory) Load(context.Context, string, string) (*State, int64, error) {
	return m.s.Clone(), m.revision, nil
}
func (m *memory) Save(_ context.Context, _, _ string, revision int64, s *State) (int64, error) {
	if revision != m.revision {
		return 0, ErrConflict
	}
	m.s, m.revision = s, revision+1
	return m.revision, nil
}
func (m *memory) Revisions(context.Context) (map[string]int64, error) {
	return map[string]int64{"t": m.revision}, nil
}

func apply(t *testing.T, s *State, name, body string) *State {
	t.Helper()
	next, err := Apply(s, name, []byte(body), Actor{User: "u", Employee: DefaultEmployee, Now: time.Now()})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return next
}

func close2(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestCountryRules(t *testing.T) {
	s := Empty(time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC))
	line := func(a Amounts, id string) PayLine {
		for _, l := range a.Lines {
			if l.ID == id {
				return l
			}
		}
		return PayLine{}
	}
	run := func(currency string, ctc float64) Amounts {
		return s.payWith(Person{ID: "x", Currency: currency, CTC: ctc, State: "Karnataka"}, Adjustment{})
	}

	// US: $120,000 a year, single filer. Federal tax on 103,900 taxable is 17,570.
	us := run("USD", 120000)
	if !close2(us.TDS, 17570.0/12) || !close2(line(us, "ss").Employee, 620) || !close2(line(us, "medicare").Employee, 145) {
		t.Errorf("US: %+v", us)
	}
	// Germany: the health ceiling limits contributions.
	de := run("EUR", 120000)
	if !close2(line(de, "health").Employee, 5812.5*0.0875) || !close2(line(de, "pension").Employee, 8450*0.093) || de.TDS <= 0 {
		t.Errorf("DE: %+v", de)
	}
	// UK: 36,000 a year: (36,000-12,570) at 20%, and 8% NI above 1,048 a month.
	gb := run("GBP", 36000)
	if !close2(gb.TDS, 4686.0/12) || !close2(line(gb, "ni").Employee, (3000-1048)*0.08) || !close2(line(gb, "pension").Employer, (3000-520)*0.03) {
		t.Errorf("GB: %+v", gb)
	}
	// India: the PF ceiling in force depends on the month.
	if got := run("INR", 1200000).PF; got != 3000 {
		t.Errorf("October 2026 PF %v", got)
	}
	s.Run.Month = "August 2026"
	if got := run("INR", 1200000).PF; got != 1800 {
		t.Errorf("August 2026 PF %v", got)
	}

	// Surcharge marginal relief: just over 50 lakh costs no more than the extra income (plus cess).
	s.Run.Month = "October 2026"
	rules := s.rulesFor("IN", s.Run.Month)
	below, above := yearTax(rules, "new", 5075000, 0), yearTax(rules, "new", 5085000, 0)
	if above-below > 10000*1.04+1 {
		t.Errorf("surcharge step %v", above-below)
	}
}

func TestOrganizationRules(t *testing.T) {
	s := Seed()
	before := s.payWith(s.People[0], Adjustment{})
	rules := s.countryRules("IN")
	raw, err := json.Marshal(rules)
	if err != nil {
		t.Fatal(err)
	}
	var edited CountryRules
	if err := json.Unmarshal(raw, &edited); err != nil {
		t.Fatal(err)
	}
	for i := range edited.Versions {
		edited.Versions[i].Contributions[0].Employee = 0.1
	}
	body, _ := json.Marshal(map[string]any{"country": "IN", "rules": edited})
	next := apply(t, s, "rules.save", string(body))
	if after := next.payWith(next.People[0], Adjustment{}); !close2(after.PF, before.PF*10/12) {
		t.Errorf("edited PF rate: %v, was %v", after.PF, before.PF)
	}
	if view := next.WithRules(); len(view.Rules) != 4 || len(view.CustomRules) != 1 {
		t.Errorf("view rules %d custom %v", len(view.Rules), view.CustomRules)
	}
	if back := apply(t, next, "rules.reset", `{"country":"IN"}`); len(back.Rules) != 0 {
		t.Error("reset kept the organization's rules")
	}
	edited.Versions[0].Structure.Basic = 0.9
	body, _ = json.Marshal(map[string]any{"country": "IN", "rules": edited})
	if _, err := Apply(s, "rules.save", body, Actor{Now: time.Now()}); err == nil {
		t.Error("a structure above 100% was accepted")
	}
	if err := (Access{Role: AccessHR}).Permit("rules.save"); err == nil {
		t.Error("HR may edit rules")
	}
}

func TestLoansJoinersAndWorker(t *testing.T) {
	s := Seed()
	s.Run.Month = "October 2026"
	p := s.People[0]
	full := s.payWith(p, Adjustment{})

	s = apply(t, s, "loan.save", `{"employeeId":"`+p.ID+`","title":"Advance","monthly":5000,"balance":8000}`)
	with := s.payWith(p, Adjustment{})
	if !close2(full.Net-with.Net, 5000) {
		t.Fatalf("recovery %v", full.Net-with.Net)
	}

	joiner := p
	joiner.Joined = "2026-10-17"
	if days := s.lossOfPay(joiner); !close2(days, 16.0*30/31) {
		t.Errorf("joiner loses %v days", days)
	}

	s.Run.Stage = 4
	for i := range s.POS.Shifts {
		s.POS.Shifts[i].Approved = true
	}
	m := &memory{s: s.QueuePayroll(Actor{User: "admin", Now: time.Now()}), revision: 1}
	if err := ProcessQueued(context.Background(), m, map[string]int64{}); err != nil {
		t.Fatal(err)
	}
	if !m.s.Run.Paid || m.s.Run.Queued != nil || m.s.Loans[0].Balance != 3000 {
		t.Fatalf("paid=%v queued=%v balance=%v", m.s.Run.Paid, m.s.Run.Queued, m.s.Loans[0].Balance)
	}
}

// db-svc's seed must be the rules these tests check.
func TestSeededRulesMatch(t *testing.T) {
	seed, err := os.ReadFile("../../../../indyzai.db-svc/migrations/mysql/payroll/002_rules.sql")
	if err != nil {
		t.Skip("indyzai.db-svc is not checked out")
	}
	var rows []ruleRow
	for _, m := range regexp.MustCompile(`VALUES \('(\w\w)', '([0-9-]{10})',\s+'(.*)'\);`).FindAllSubmatch(seed, -1) {
		rows = append(rows, ruleRow{string(m[1]), string(m[2]), string(m[3])})
	}
	seeded, err := joinVersions(rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, country := range countries {
		raw, err := os.ReadFile("testdata/rules/" + country + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var want CountryRules
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(seeded[country], want) {
			t.Errorf("%s: testdata/rules differs from the db-svc seed", country)
		}
	}
}
