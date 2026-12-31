package exactmath

import "math"

// double is a number with about 106 bits: the sum of a float64 and a much
// smaller one that holds the next digits.
type double struct{ hi, lo float64 }

func (a double) float() float64 { return a.hi + a.lo }

// sum adds two float64 without loss.
func sum(a, b float64) double {
	s := a + b
	v := s - a
	return double{s, (a - (s - v)) + (b - v)}
}

// product multiplies two float64 without loss.
func product(a, b float64) double {
	p := float64(a * b)
	return double{p, math.FMA(a, b, -p)}
}

func (a double) add(b double) double {
	high, low := sum(a.hi, b.hi), sum(a.lo, b.lo)
	high = sum(high.hi, high.lo+low.hi)
	return sum(high.hi, high.lo+low.lo)
}

func (a double) neg() double { return double{-a.hi, -a.lo} }

func (a double) mul(b double) double {
	p := product(a.hi, b.hi)
	return sum(p.hi, p.lo+(float64(a.hi*b.lo)+float64(a.lo*b.hi)))
}

func (a double) div(b double) double {
	first := a.hi / b.hi
	rest := a.add(b.mul(double{first, 0}).neg())
	second := rest.hi / b.hi
	rest = rest.add(b.mul(double{second, 0}).neg())
	return sum(first, second).add(double{rest.hi / b.hi, 0})
}

// scale multiplies by a power of two.
func (a double) scale(exponent int) double {
	return double{math.Ldexp(a.hi, exponent), math.Ldexp(a.lo, exponent)}
}

// inverseFactorials holds 1/n!.
var inverseFactorials = func() (inverses [30]double) {
	inverses[0] = double{1, 0}
	for n := 1; n < len(inverses); n++ {
		inverses[n] = inverses[n-1].div(double{float64(n), 0})
	}
	return inverses
}()

// series adds xⁿ/n! for n = first, first+step, … The sign of each term after the
// first is multiplied by sign. The absolute value of x must not exceed 1.
func series(x double, first, step int, sign float64) double {
	power := double{sign, 0}
	for range step {
		power = power.mul(x)
	}
	last := first + (len(inverseFactorials)-1-first)/step*step
	total := inverseFactorials[last]
	for n := last - step; n >= first; n -= step {
		total = total.mul(power).add(inverseFactorials[n])
	}
	if first == 1 {
		total = total.mul(x)
	}
	return total
}
