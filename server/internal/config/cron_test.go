package config

import (
	"encoding/json"
	"os"
	"testing"
)

type cronCase struct {
	Expr  string `json:"expr"`
	Valid bool   `json:"valid"`
}

func loadCronGolden(t *testing.T) []cronCase {
	t.Helper()
	b, err := os.ReadFile("testdata/cron-golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []cronCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 60 {
		t.Fatalf("golden has only %d cases", len(cases))
	}
	return cases
}

func TestValidCronMatchesCronValidator(t *testing.T) {
	for _, c := range loadCronGolden(t) {
		if got := ValidCron(c.Expr); got != c.Valid {
			t.Errorf("ValidCron(%q) = %v, want %v", c.Expr, got, c.Valid)
		}
	}
}

func TestCronParserAcceptsEverythingValid(t *testing.T) {
	for _, c := range loadCronGolden(t) {
		if !c.Valid {
			continue
		}
		if _, err := CronParser.Parse(c.Expr); err != nil {
			t.Errorf("CronParser.Parse(%q): %v", c.Expr, err)
		}
	}
}
