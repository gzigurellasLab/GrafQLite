package cypher

import "testing"

// The digits are those of Neo4j 2026.11.
func TestDigitsOfMathematicalFunctions(t *testing.T) {
	g := fixture(t)
	for expression, want := range map[string]float64{
		"log(3)":         1.0986122886681098,
		"sin(pi())":      1.2246467991473532e-16,
		"sin(2.0)":       0.9092974268256817,
		"tan(1e300)":     1.4214488238747245,
		"cosh(1)":        1.543080634815244,
		"coth(2)":        1.037314720727548,
		"acos(0.5)":      1.0471975511965979,
		"atan(-4)":       -1.3258176636680326,
		"atan2(0.1, 5)":  0.019997333973150535,
		"1.1 ^ 2":        1.2100000000000002,
		"10 ^ -5":        1e-5,
		"haversin(0.07)": 0.0012244998733602075,
		"point.distance(point({x: 44.244610160292694, y: 43.52165806693128}), point({x: 106.26968360365078, y: 79.64105107986904}))":                               71.77548528067936,
		"point.distance(point({longitude: 44.244610160292694, latitude: 43.52165806693128}), point({longitude: 106.26968360365078, latitude: 79.64105107986904}))": 4718896.444655232,
		"point.distance(point({x: 1e200, y: 0}), point({x: 0, y: 0}))":                                                                                             1e200,
	} {
		if got := run(t, g, "CYPHER 25 RETURN "+expression).Rows[0][0]; got != want {
			t.Errorf("%s gives %v, want %v", expression, got, want)
		}
	}
}
