package workspace

import (
	"encoding/json"
	"os"
)

// Seed is a fictional workspace for tests (testdata/seed.json). It is not part of the service.
func Seed() *State {
	raw, err := os.ReadFile("testdata/seed.json")
	if err != nil {
		panic(err)
	}
	s := &State{}
	if err := json.Unmarshal(raw, s); err != nil {
		panic(err)
	}
	s.normalize()
	return s
}
