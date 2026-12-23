package workspace

// The country rule engine. Rates, thresholds, leave and settlement terms are data: the defaults are rows of
// pay_rules (seeded by indyzai.db-svc) and an organization may keep its own in its workspace. This file only
// evaluates them; payroll.payroll-ui does the same in src/lib/demo/engine.ts. The float64 conversions stop
// fused multiply-add, which the UI does not do.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync/atomic"
	"time"
)

type slab struct {
	UpTo float64 `json:"upTo,omitempty"` // 0: no limit
	Rate float64 `json:"rate"`
}

type zone struct {
	UpTo   float64 `json:"upTo,omitempty"`
	A      float64 `json:"a"`
	B      float64 `json:"b"`
	C      float64 `json:"c"`
	Offset float64 `json:"offset"`
}

type regime struct {
	StandardDeduction   float64  `json:"standardDeduction"`
	TaperAbove          float64  `json:"taperAbove,omitempty"`
	TaperRate           float64  `json:"taperRate,omitempty"`
	Declarations        bool     `json:"declarations,omitempty"`
	DeductContributions []string `json:"deductContributions,omitempty"`
	Slabs               []slab   `json:"slabs,omitempty"`
	Zones               []zone   `json:"zones,omitempty"`
	Rebate              *struct {
		UpTo           float64 `json:"upTo"`
		Max            float64 `json:"max"`
		MarginalRelief bool    `json:"marginalRelief,omitempty"`
	} `json:"rebate,omitempty"`
	Surcharge []struct {
		Above float64 `json:"above"`
		Rate  float64 `json:"rate"`
	} `json:"surcharge,omitempty"`
	Surtax *struct {
		Rate       float64 `json:"rate"`
		ExemptUpTo float64 `json:"exemptUpTo"`
		PhaseIn    float64 `json:"phaseIn"`
	} `json:"surtax,omitempty"`
	Cess float64 `json:"cess,omitempty"`
}

type contribution struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Base     string  `json:"base"`
	Employee float64 `json:"employee"`
	Employer float64 `json:"employer"`
	From     float64 `json:"from,omitempty"`
	Cap      float64 `json:"cap,omitempty"`
	MinGross float64 `json:"minGross,omitempty"`
	MaxGross float64 `json:"maxGross,omitempty"`
}

type bands struct {
	Bands []struct {
		UpTo   float64 `json:"upTo,omitempty"`
		Amount float64 `json:"amount"`
	} `json:"bands"`
	February float64 `json:"february,omitempty"`
}

type levy struct {
	ID      string           `json:"id"`
	Name    string           `json:"name"`
	ByState map[string]bands `json:"byState,omitempty"`
	Default bands            `json:"default"`
}

// Rules are one country's payroll rules from a date on.
type Rules struct {
	EffectiveFrom string `json:"effectiveFrom"`
	Structure     struct {
		Basic   float64 `json:"basic"`
		HRA     float64 `json:"hra"`
		Special float64 `json:"special"`
	} `json:"structure"`
	Contributions []contribution `json:"contributions"`
	Levies        []levy         `json:"levies"`
	IncomeTax     struct {
		Default string            `json:"default"`
		Regimes map[string]regime `json:"regimes"`
	} `json:"incomeTax"`
	Leave map[string]struct {
		Days         float64 `json:"days"`
		CarryForward float64 `json:"carryForward,omitempty"`
	} `json:"leave"`
	Holidays   []string `json:"holidays"`
	Settlement struct {
		Gratuity *struct {
			MinYears float64 `json:"minYears"`
			Days     float64 `json:"days"`
			Divisor  float64 `json:"divisor"`
			Cap      float64 `json:"cap,omitempty"`
		} `json:"gratuity,omitempty"`
		Encashment *struct {
			Leave   string  `json:"leave"`
			Divisor float64 `json:"divisor"`
		} `json:"encashment,omitempty"`
	} `json:"settlement"`
	Notes []string `json:"notes,omitempty"`
}

// CountryRules are one country's rules over time, oldest first.
type CountryRules struct {
	Country  string   `json:"country"`
	Currency string   `json:"currency"`
	TaxYear  string   `json:"taxYear"`
	Sources  []string `json:"sources,omitempty"`
	Versions []Rules  `json:"versions"`
}

var defaultRules atomic.Pointer[map[string]CountryRules]

// SetDefaultRules installs the rules of every supported country.
func SetDefaultRules(rules map[string]CountryRules) error {
	for _, country := range countries {
		r, ok := rules[country]
		if !ok || r.Country != country {
			return fmt.Errorf("rules of %s are missing", country)
		}
		if err := r.check(); err != nil {
			return fmt.Errorf("rules of %s: %w", country, err)
		}
	}
	defaultRules.Store(&rules)
	return nil
}

// LoadDefaultRules reads the default rules from pay_rules: one row for each version of a country's rules.
func LoadDefaultRules(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT country, effective_from, document FROM pay_rules ORDER BY country, effective_from")
	if err != nil {
		return err
	}
	defer rows.Close()
	var stored []ruleRow
	for rows.Next() {
		var r ruleRow
		if err := rows.Scan(&r.country, &r.effectiveFrom, &r.document); err != nil {
			return err
		}
		stored = append(stored, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	out, err := joinVersions(stored)
	if err != nil {
		return err
	}
	return SetDefaultRules(out)
}

type ruleRow struct{ country, effectiveFrom, document string }

// joinVersions makes each country's rules from its rows, oldest first. The row's date is the version's, and
// the newest row names the currency, tax year and sources.
func joinVersions(rows []ruleRow) (map[string]CountryRules, error) {
	out := map[string]CountryRules{}
	for _, row := range rows {
		var r CountryRules
		if err := json.Unmarshal([]byte(row.document), &r); err != nil || len(r.Versions) != 1 {
			return nil, fmt.Errorf("rules of %s from %s are not one version", row.country, row.effectiveFrom)
		}
		r.Versions[0].EffectiveFrom = row.effectiveFrom
		r.Versions = append(out[row.country].Versions, r.Versions[0])
		out[row.country] = r
	}
	return out, nil
}

// DefaultRules are the rules of every supported country as installed, without any organization's changes.
// They are public figures, served to the salary calculator.
func DefaultRules() map[string]CountryRules { return defaults() }

func defaults() map[string]CountryRules {
	if m := defaultRules.Load(); m != nil {
		return *m
	}
	return nil
}

// countryRules are the organization's rules for a country, else the default.
func (s *State) countryRules(country string) CountryRules {
	if r, ok := s.Rules[country]; ok {
		return r
	}
	return defaults()[country]
}

// WithRules is s as a client gets it: with the rules in force for every country, naming the customized ones.
func (s *State) WithRules() *State {
	out := *s
	out.Received, out.Inbox = nil, slices.Clone(s.Inbox)
	for i := range out.Inbox {
		out.Inbox[i].Data = nil
	}
	out.Rules, out.CustomRules = map[string]CountryRules{}, nil
	for _, country := range countries {
		out.Rules[country] = s.countryRules(country)
		if _, ok := s.Rules[country]; ok {
			out.CustomRules = append(out.CustomRules, country)
		}
	}
	return &out
}

// dropDefaultRules undoes WithRules on a restored backup: only rules that differ are the organization's own.
func (s *State) dropDefaultRules() {
	for country, r := range s.Rules {
		if same(r, defaults()[country]) {
			delete(s.Rules, country)
		}
	}
	s.CustomRules = nil
}

// check rejects rules the engine cannot evaluate sensibly.
func (c CountryRules) check() error {
	if len(c.Versions) == 0 || len(c.Versions) > 50 {
		return errors.New("Keep between 1 and 50 rule versions.")
	}
	previous := ""
	for _, v := range c.Versions {
		if _, err := time.Parse(time.DateOnly, v.EffectiveFrom); err != nil || v.EffectiveFrom <= previous {
			return errors.New("Each version needs its own effective date (YYYY-MM-DD), oldest first.")
		}
		previous = v.EffectiveFrom
		if err := v.check(); err != nil {
			return fmt.Errorf("Version %s: %w", v.EffectiveFrom, err)
		}
	}
	return nil
}

func rate(v float64) bool { return v >= 0 && v <= 1 }

// ascending reports whether band limits rise and only the last is open (0).
func ascending(limits []float64) bool {
	previous := 0.0
	for i, v := range limits {
		last := i == len(limits)-1
		if last != (v == 0) || !last && v <= previous {
			return false
		}
		previous = v
	}
	return len(limits) > 0
}

func (r Rules) check() error {
	s := r.Structure
	if !rate(s.Basic) || !rate(s.HRA) || !rate(s.Special) || math.Abs(s.Basic+s.HRA+s.Special-1) > 1e-9 {
		return errors.New("Basic, HRA and special allowance must add up to 100%.")
	}
	ids := map[string]bool{}
	for _, c := range r.Contributions {
		if c.ID == "" || c.Name == "" || ids[c.ID] || (c.Base != "basic" && c.Base != "gross") || !rate(c.Employee) || !rate(c.Employer) ||
			!nonNegative(c.From, c.Cap, c.MinGross, c.MaxGross) || (c.Cap > 0 && c.Cap <= c.From) {
			return fmt.Errorf("check the contribution %q: unique id, base basic or gross, rates from 0 to 1, limit above the threshold.", c.ID)
		}
		ids[c.ID] = true
	}
	for _, l := range r.Levies {
		if l.ID == "" || l.Name == "" || ids[l.ID] {
			return errors.New("Each levy needs its own id and a name.")
		}
		ids[l.ID] = true
		tables := []bands{l.Default}
		for _, t := range l.ByState {
			tables = append(tables, t)
		}
		for _, t := range tables {
			limits := []float64{}
			for _, b := range t.Bands {
				if b.Amount < 0 {
					return errors.New("Levy amounts cannot be negative.")
				}
				limits = append(limits, b.UpTo)
			}
			if !ascending(limits) || t.February < 0 {
				return fmt.Errorf("%s bands must rise, with only the last one open.", l.Name)
			}
		}
	}
	if _, ok := r.IncomeTax.Regimes[r.IncomeTax.Default]; !ok {
		return errors.New("The default tax regime does not exist.")
	}
	for name, g := range r.IncomeTax.Regimes {
		limits := []float64{}
		for _, v := range g.Slabs {
			if !rate(v.Rate) {
				return errors.New("Tax rates run from 0 to 1.")
			}
			limits = append(limits, v.UpTo)
		}
		for _, z := range g.Zones {
			limits = append(limits, z.UpTo)
		}
		if (len(g.Slabs) > 0) == (len(g.Zones) > 0) || !ascending(limits) || !rate(g.Cess) ||
			!nonNegative(g.StandardDeduction, g.TaperAbove, g.TaperRate) {
			return fmt.Errorf("check the %s regime: slabs must rise, with only the last one open.", name)
		}
		for _, v := range g.Surcharge {
			if v.Above < 0 || !rate(v.Rate) {
				return errors.New("Check the surcharge.")
			}
		}
	}
	for _, kind := range []string{"Annual", "Sick", "Casual"} {
		if l, ok := r.Leave[kind]; !ok || l.Days < 0 || l.Days > 366 || l.CarryForward < 0 {
			return fmt.Errorf("Set the %s leave days (0 to 366).", kind)
		}
	}
	for _, h := range r.Holidays {
		if _, err := time.Parse("2006-01-02", "2024-"+h); err != nil {
			return errors.New("Holidays are written MM-DD.")
		}
	}
	if g := r.Settlement.Gratuity; g != nil && (g.Divisor <= 0 || !nonNegative(g.MinYears, g.Days, g.Cap)) {
		return errors.New("Check the gratuity terms.")
	}
	if e := r.Settlement.Encashment; e != nil && e.Divisor <= 0 {
		return errors.New("Check the leave encashment divisor.")
	}
	return nil
}

func countryOf(currency string) string {
	for country, c := range countryCurrency {
		if c == currency {
			return country
		}
	}
	return defaultCountry
}

// periodStart is the first day of a payroll month ("October 2026"); false when it is not one.
func periodStart(month string) (time.Time, bool) {
	t, err := time.Parse("January 2006", month)
	return t, err == nil
}

// rulesFor are the rules in force in the payroll month: the latest version that has started, else the first.
// Without a month, the latest.
func (s *State) rulesFor(country, month string) Rules {
	versions := s.countryRules(country).Versions
	if len(versions) == 0 {
		panic("workspace: no rules for " + country + "; SetDefaultRules was not called")
	}
	start, ok := periodStart(month)
	if !ok {
		return versions[len(versions)-1]
	}
	out := versions[0]
	for _, v := range versions {
		if v.EffectiveFrom <= start.Format(time.DateOnly) {
			out = v
		}
	}
	return out
}

func slabTax(r regime, taxable float64) float64 {
	if len(r.Zones) > 0 {
		x := math.Floor(taxable)
		for _, z := range r.Zones {
			if z.UpTo == 0 || x <= z.UpTo {
				y := (x - z.Offset) / 10000
				return float64((float64(z.A*y)+z.B)*y) + z.C
			}
		}
		return 0
	}
	tax, previous := 0.0, 0.0
	for _, s := range r.Slabs {
		upTo := s.UpTo
		if upTo == 0 {
			upTo = math.Inf(1)
		}
		tax += float64(math.Max(0, math.Min(taxable, upTo)-previous) * s.Rate)
		previous = upTo
	}
	return tax
}

// contributionAmounts are a month's shares of one contribution.
func contributionAmounts(c contribution, basic, gross float64) (employee, employer float64) {
	if (c.MaxGross > 0 && gross > c.MaxGross) || gross < c.MinGross {
		return 0, 0
	}
	base := gross
	if c.Base == "basic" {
		base = basic
	}
	if c.Cap > 0 {
		base = math.Min(base, c.Cap)
	}
	base = math.Max(0, base-c.From)
	return float64(base * c.Employee), float64(base * c.Employer)
}

// yearTax is a year's income tax on salary under one regime. declared is the capped investment declarations,
// used only by regimes that allow them.
func yearTax(rules Rules, name string, salary, declared float64) float64 {
	r, ok := rules.IncomeTax.Regimes[name]
	if !ok {
		r = rules.IncomeTax.Regimes[rules.IncomeTax.Default]
	}
	deduction := r.StandardDeduction
	if r.TaperRate > 0 {
		deduction = math.Max(0, deduction-float64(math.Max(0, salary-r.TaperAbove)*r.TaperRate))
	}
	if r.Declarations {
		deduction += declared
	}
	monthly := salary / 12
	for _, c := range rules.Contributions {
		if slices.Contains(r.DeductContributions, c.ID) {
			employee, _ := contributionAmounts(c, monthly*rules.Structure.Basic, monthly)
			deduction += float64(employee * 12)
		}
	}
	taxable := math.Max(0, salary-deduction)
	tax := slabTax(r, taxable)
	if r.Rebate != nil {
		if taxable <= r.Rebate.UpTo {
			tax -= math.Min(tax, r.Rebate.Max)
		} else if r.Rebate.MarginalRelief {
			tax = math.Min(tax, taxable-r.Rebate.UpTo)
		}
	}
	rate, above, previous := 0.0, 0.0, 0.0
	for _, s := range r.Surcharge {
		if taxable > s.Above {
			previous, rate, above = rate, s.Rate, s.Above
		}
	}
	if rate > 0 {
		// Marginal relief: crossing a threshold never costs more than the income above it.
		limit := float64(slabTax(r, above)*(1+previous)) + (taxable - above)
		tax = math.Min(float64(tax*(1+rate)), limit)
	}
	if s := r.Surtax; s != nil && tax > s.ExemptUpTo {
		tax += math.Min(float64(tax*s.Rate), float64((tax-s.ExemptUpTo)*s.PhaseIn))
	}
	return math.Round(tax * (1 + r.Cess))
}

// levyAmount is a flat monthly levy chosen by state and pay band.
func levyAmount(l levy, state, month string, gross float64) float64 {
	b, ok := l.ByState[state]
	if !ok {
		b = l.Default
	}
	amount := 0.0
	for _, band := range b.Bands {
		if band.UpTo == 0 || gross <= band.UpTo {
			amount = band.Amount
			break
		}
	}
	if start, ok := periodStart(month); ok && amount > 0 && b.February > 0 && start.Month() == time.February {
		return b.February
	}
	return amount
}
