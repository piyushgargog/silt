package siltpm

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRoutinesAndTimers(t *testing.T) {
	fixture(t)
	invoke(t, 0, "init", "P")
	invoke(t, 0, "habit", "add", "Walk")
	invoke(t, 0, "habit", "check", "H1")
	invoke(t, 0, "habit", "check", "H1")
	invoke(t, 0, "repeat", "add", "Read")
	invoke(t, 0)
	invoke(t, 0)
	invoke(t, 0, "focus", "T1", "--for", "8m")
	invoke(t, 4, "time", "start", "T1")
	invoke(t, 0, "focus", "status")
	invoke(t, 0, "time", "stop")
	invoke(t, 0, "journal", "PRIVATE")
	b, _ := json.Marshal(invoke(t, 0, "export"))
	if strings.Contains(string(b), "PRIVATE") || strings.Contains(string(b), "Walk") {
		t.Fatal(string(b))
	}
	s := invoke(t, 0, "report")["data"].(map[string]any)
	if s["Habits"] != float64(1) {
		t.Fatal(s)
	}
	p, e := opened(t).resolve()
	if e != nil {
		t.Fatal(e)
	}
	if len(p.Tasks) != 1 || p.materialize(time.Now().AddDate(0, 0, 1)) != 1 || p.materialize(time.Now().AddDate(0, 0, 1)) != 0 {
		t.Fatal("wrong occurrence count")
	}
}
func TestTimeWindow(t *testing.T) {
	now := time.Date(2027, 1, 5, 1, 0, 0, 0, time.UTC)
	p := Project{Sessions: []Session{{Start: now.Add(-70 * time.Minute), Kind: "focus", Limit: 25 * time.Minute}}}
	if s := p.stats(now, 1); s.HumanSeconds != 900 || s.FocusSessions != 1 {
		t.Fatal(s)
	}
}
