package workspace

import (
	"encoding/json"
	"os"
)

// The tests use testdata/rules, which is what indyzai.db-svc seeds into pay_rules.
func init() {
	rules := map[string]CountryRules{}
	for _, country := range countries {
		raw, err := os.ReadFile("testdata/rules/" + country + ".json")
		if err != nil {
			panic(err)
		}
		var r CountryRules
		if err := json.Unmarshal(raw, &r); err != nil {
			panic(err)
		}
		rules[country] = r
	}
	if err := SetDefaultRules(rules); err != nil {
		panic(err)
	}
}
