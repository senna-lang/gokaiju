package main

import "testing"

func TestOracleRetainsConflictingInitialRun(t *testing.T) {
	outcomes := []Outcome{outcomeFail, outcomePass, outcomePass, outcomePass}
	runner := func(string, string, string) (Outcome, error) {
		result := outcomes[0]
		outcomes = outcomes[1:]
		return result, nil
	}
	result, err := checkMutant(key{"a.go", 4, 8, "ARITHMETIC_BASE"}, "LIVED", moduleDir(t), ".", runner, 1)
	if err != nil || result.Verdict != unstable {
		t.Fatalf("mixed observed outcomes must remain UNSTABLE: verdict=%s err=%v", result.Verdict, err)
	}
}
