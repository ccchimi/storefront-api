package money

import (
	"encoding/json"
	"testing"
)

func TestParse(t *testing.T) {
	for in, want := range map[string]Cents{"0": 0, "12": 1200, "12.5": 1250, "19.99": 1999, "0.01": 1, "999999999999999.99": 99999999999999999} {
		if got, err := Parse(in); err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", ".5", "1.", "1.234", "-1", "+1", "1e3", "1,5", " 1", "١", "9999999999999999"} {
		if got, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %d, want an error", in, got)
		}
	}
}

func TestJSON(t *testing.T) {
	b, err := json.Marshal([]Cents{5, -123456})
	if err != nil || string(b) != `["0.05","-1234.56"]` {
		t.Fatalf("got %s, %v", b, err)
	}
	var c Cents
	if err := json.Unmarshal([]byte(`12.5`), &c); err == nil {
		t.Error("a JSON number was accepted as an amount")
	}
}
