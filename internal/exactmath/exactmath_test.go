package exactmath

import (
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

var functions = map[string]func(x, y float64) float64{
	"sin": of(Sin), "cos": of(Cos), "tan": of(Tan), "cot": of(Cot),
	"asin": of(Asin), "acos": of(Acos), "atan": of(Atan), "atan2": Atan2,
	"exp": of(Exp), "log": of(Log), "log10": of(Log10), "pow": Pow,
	"sinh": of(Sinh), "cosh": of(Cosh), "tanh": of(Tanh), "coth": of(Coth),
	"haversin": of(Haversin),
}

func of(function func(float64) float64) func(x, y float64) float64 {
	return func(x, _ float64) float64 { return function(x) }
}

func TestSameDigitsAsNeo4j(t *testing.T) {
	data, err := os.ReadFile("testdata/neo4j.txt")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n")[1:] {
		fields := strings.Fields(line)
		numbers := make([]float64, len(fields)-1)
		for i, field := range fields[1:] {
			if numbers[i], err = strconv.ParseFloat(field, 64); err != nil {
				t.Fatal(err)
			}
		}
		seen[fields[0]] = true
		want := numbers[len(numbers)-1]
		if got := functions[fields[0]](numbers[0], numbers[1%len(numbers)]); !same(got, want) {
			t.Errorf("%s gives %v", line, got)
		}
	}
	if len(seen) != len(functions) {
		t.Errorf("the data has %d of %d functions", len(seen), len(functions))
	}
}

func TestSpecialValues(t *testing.T) {
	inf, nan := math.Inf(1), math.NaN()
	for _, test := range []struct {
		name       string
		x, y, want float64
	}{
		{"sin", 0, 0, 0}, {"sin", inf, 0, nan}, {"sin", nan, 0, nan}, {"cos", 0, 0, 1}, {"cos", -inf, 0, nan},
		{"tan", inf, 0, nan}, {"sin", 5e-324, 0, 5e-324}, {"tan", -5e-324, 0, -5e-324},
		{"exp", inf, 0, inf}, {"exp", -inf, 0, 0}, {"exp", nan, 0, nan}, {"exp", 0, 0, 1}, {"exp", 710, 0, inf}, {"exp", -746, 0, 0},
		{"exp", 709.782712893384, 0, 1.7976931348622732e308}, {"exp", 1e-300, 0, 1},
		{"log", 0, 0, -inf}, {"log", -1, 0, nan}, {"log", inf, 0, inf}, {"log", nan, 0, nan}, {"log", 1, 0, 0}, {"log", 5e-324, 0, -744.4400719213812},
		{"log10", 1000, 0, 3}, {"log10", 1e-5, 0, -5}, {"log10", 0, 0, -inf}, {"log10", 1e300, 0, 300},
		{"pow", 2, 10, 1024}, {"pow", 10, 300, 1e300}, {"pow", 0, 0, 1}, {"pow", 0, -1, inf}, {"pow", -8, 1.0 / 3, nan}, {"pow", -2, 3, -8},
		{"pow", 2, -1074, 5e-324}, {"pow", 1e200, 2, inf}, {"pow", 1e-200, 2, 0}, {"pow", 7, 1, 7}, {"pow", 9, 0.5, 3}, {"pow", 1, 1e300, 1}, {"pow", 0.1, 2, 0.010000000000000002},
		{"pow", 1, inf, nan}, {"pow", -1, -inf, nan}, {"pow", 1, nan, nan}, {"pow", 2, -inf, 0},
		{"tanh", inf, 0, 1}, {"tanh", -inf, 0, -1}, {"tanh", 0, 0, 0}, {"tanh", 1e-200, 0, 1e-200},
		{"asin", 2, 0, nan}, {"asin", 1, 0, math.Pi / 2}, {"atan", inf, 0, math.Pi / 2}, {"atan", -inf, 0, -math.Pi / 2},
		{"atan2", 0, -1, math.Pi}, {"atan2", 1, 0, math.Pi / 2}, {"atan2", 0, 0, 0}, {"atan2", nan, 1, nan}, {"atan2", inf, inf, math.Pi / 4},
		{"sinh", 1000, 0, inf}, {"cosh", -1000, 0, inf}, {"sinh", nan, 0, nan}, {"cosh", 0, 0, 1},
	} {
		if got := functions[test.name](test.x, test.y); !same(got, test.want) {
			t.Errorf("%s(%v, %v) = %v, want %v", test.name, test.x, test.y, got, test.want)
		}
	}
	if got := Sin(math.Copysign(0, -1)); !math.Signbit(got) {
		t.Errorf("Sin(-0.0) = %v", got)
	}
}

func same(a, b float64) bool { return a == b || math.IsNaN(a) && math.IsNaN(b) }

func BenchmarkSin(b *testing.B) {
	for i := range b.N {
		Sin(float64(i) * 0.001)
	}
}

func BenchmarkPow(b *testing.B) {
	for i := range b.N {
		Pow(float64(i)*0.001, 1.5)
	}
}
