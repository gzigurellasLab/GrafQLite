package tck

import "testing"

func TestStrictRunnerTurnsSkippedScenarioIntoFailure(t *testing.T) {
	scenario := &Scenario{
		Name:  "sorted result setup",
		Steps: []Step{{Text: "result sorted by value"}},
	}

	strict := NewRunner()
	strict.Strict = true
	strict.RunScenario("strict", scenario)
	if strict.Skipped != 0 || strict.Failed != 1 || strict.Total != 1 {
		t.Fatalf("strict result = passed=%d failed=%d skipped=%d total=%d", strict.Passed, strict.Failed, strict.Skipped, strict.Total)
	}
	if len(strict.Failures) != 1 || !strict.Failures[0].Failed {
		t.Fatalf("strict failure record = %#v", strict.Failures)
	}

	nonstrict := NewRunner()
	nonstrict.RunScenario("non-strict", scenario)
	if nonstrict.Skipped != 1 || nonstrict.Failed != 0 || nonstrict.Total != 0 {
		t.Fatalf("non-strict result = passed=%d failed=%d skipped=%d total=%d", nonstrict.Passed, nonstrict.Failed, nonstrict.Skipped, nonstrict.Total)
	}
}
