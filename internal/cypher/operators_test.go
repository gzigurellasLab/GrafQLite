package cypher

import "testing"

// The results were observed on Neo4j 5.26.31.
func TestAnOperandHasOnePredicate(t *testing.T) {
	for expression, valid := range map[string]bool{
		`1 IN [1] IN [true]`:                  false,
		`'a' STARTS WITH 'a' STARTS WITH 'a'`: false,
		`'a' CONTAINS 'a' IN [true]`:          false,
		`'a' =~ 'a' =~ 'a'`:                   false,
		`'a' =~ 'a' IN [true]`:                false,
		`1 IN [1] IS NULL`:                    false,
		`'a' STARTS WITH 'a' IS NOT NULL`:     false,
		`1 IN [1] IS :: BOOLEAN`:              false,
		`1 IN [1] :: BOOLEAN`:                 false,
		`1 IS NULL IN [true]`:                 false,
		`1 IS NULL IS NULL`:                   false,
		`(1 IN [1]) IN [true]`:                true,
		`(1 IN [1]) IS NULL`:                  true,
		`1 IN [1] = true`:                     true,
		`1 = 1 IN [1]`:                        true,
		`1 IS NULL = false`:                   true,
		`1 IS :: INTEGER = true`:              true,
		`1 != 2`:                              false,
		`1 <> 2`:                              true,
		`'!=' = '!='`:                         true,
		`[1][..]`:                             false,
		`[1][0..]`:                            true,
		`[1][..1]`:                            true,
	} {
		assertAcceptance(t, "RETURN "+expression+" AS a", valid)
	}
}

func TestRegularExpressionBindsTighterThanComparison(t *testing.T) {
	for expression, want := range map[string]bool{
		`'a' = 'a' =~ 'a'`:        false,
		`'a' =~ 'a' = 'a' =~ 'a'`: true,
		`'a' + 'b' =~ 'a' + 'b'`:  true,
		`'a' =~ 'a' = true`:       true,
	} {
		if got := col(run(t, fixture(t), "RETURN "+expression), 0)[0]; got != want {
			t.Errorf("%s = %v, want %v", expression, got, want)
		}
	}
}
