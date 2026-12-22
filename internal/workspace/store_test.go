package workspace

import "testing"

func TestBind(t *testing.T) {
	for engine, want := range map[Engine]string{MySQL: "a = ? AND b = ?", Postgres: "a = $1 AND b = $2", Oracle: "a = :1 AND b = :2"} {
		if got := engine.Bind("a = ? AND b = ?"); got != want {
			t.Errorf("%s: %s", engine, got)
		}
	}
}
