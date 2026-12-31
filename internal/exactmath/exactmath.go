// Package exactmath computes mathematical functions with the same digits as
// Neo4j. The functions of the Go library differ in the last digits.
//
// Sin, Cos, Tan, Exp, Log, Log10, Pow and Tanh compute with twice the digits
// and round once, so the result is the float64 closest to the exact value.
package exactmath

import (
	"math"
	"math/big"
	"sync"
)

var (
	ln2 = double{0.6931471805599453, 2.3190468138462996e-17}
	// π/2 in three parts, for the reduction of small angles.
	halfPi = [3]float64{1.5707963267948966, 6.123233995736766e-17, -1.4973849048591833e-33}
)

// Sin returns the sine of the angle in radians.
func Sin(x float64) float64 {
	if x == 0 {
		return x
	}
	sin, _ := sinCos(x)
	return sin.float()
}

// Cos returns the cosine of the angle in radians.
func Cos(x float64) float64 {
	_, cos := sinCos(x)
	return cos.float()
}

// Tan returns the tangent of the angle in radians.
func Tan(x float64) float64 {
	if math.Abs(x) < 1e-100 {
		return x
	}
	sin, cos := sinCos(x)
	return sin.div(cos).float()
}

// Cot returns the cotangent of the angle in radians.
func Cot(x float64) float64 { return 1 / Tan(x) }

// Haversin returns half the versine of the angle in radians.
func Haversin(x float64) float64 { return (1 - Cos(x)) / 2 }

func sinCos(x float64) (sin, cos double) {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return double{math.NaN(), 0}, double{math.NaN(), 0}
	}
	if math.Abs(x) < 1e-100 {
		return double{x, 0}, double{1, 0}
	}
	quarter, rest := reduceAngle(x)
	sin, cos = series(rest, 1, 2, -1), series(rest, 0, 2, -1)
	switch quarter {
	case 1:
		return cos, sin.neg()
	case 2:
		return sin.neg(), cos.neg()
	case 3:
		return cos.neg(), sin
	}
	return sin, cos
}

// reduceAngle returns the angle without its quarter turns, and their number
// modulo 4.
func reduceAngle(x float64) (quarter int, rest double) {
	if math.Abs(x) > 1<<16 {
		return reduceLargeAngle(x)
	}
	turns := math.RoundToEven(x / halfPi[0])
	rest = double{x, 0}
	for _, part := range halfPi {
		rest = rest.add(product(-turns, part))
	}
	return int(turns) & 3, rest
}

const fractionBits = 1300 // more than the largest exponent and 200 digits

func reduceLargeAngle(x float64) (quarter int, rest double) {
	fraction, exponent := math.Frexp(x)
	angle := big.NewInt(int64(math.Ldexp(fraction, 53)))
	angle.Lsh(angle, uint(exponent-53+fractionBits))
	quarterTurn := largeHalfPi()
	// Rounds to the closest quarter turn.
	turns := new(big.Int).Add(angle, new(big.Int).Rsh(quarterTurn, 1))
	turns.Div(turns, quarterTurn)
	angle.Sub(angle, new(big.Int).Mul(turns, quarterTurn))
	remainder := new(big.Float).SetInt(angle)
	remainder.SetMantExp(remainder, -fractionBits)
	high, _ := remainder.Float64()
	low, _ := remainder.Sub(remainder, big.NewFloat(high)).Float64()
	turns.And(turns, big.NewInt(3))
	return int(turns.Int64()), double{high, low}
}

// largeHalfPi returns π/2 with fractionBits binary places. By Machin's formula
// π/4 is 4·atan(1/5) - atan(1/239).
var largeHalfPi = sync.OnceValue(func() *big.Int {
	const guardBits = 32
	arctangentOfInverse := func(n int64) *big.Int {
		power := new(big.Int).Lsh(big.NewInt(1), fractionBits+guardBits)
		power.Div(power, big.NewInt(n))
		total := new(big.Int).Set(power)
		for k := int64(1); power.Sign() != 0; k++ {
			power.Div(power, big.NewInt(n*n))
			term := new(big.Int).Div(power, big.NewInt(2*k+1))
			if k%2 == 1 {
				term.Neg(term)
			}
			total.Add(total, term)
		}
		return total
	}
	quarter := new(big.Int).Mul(arctangentOfInverse(5), big.NewInt(4))
	quarter.Sub(quarter, arctangentOfInverse(239))
	return quarter.Rsh(quarter, guardBits-1)
})

// Exp returns e to the power of x.
func Exp(x float64) float64 {
	switch {
	case math.IsNaN(x):
		return x
	case x > 710:
		return math.Inf(1)
	case x < -746:
		return 0
	}
	return exp(double{x, 0})
}

func exp(x double) float64 {
	twos, rest := expParts(x)
	return math.Ldexp(rest.float(), twos)
}

// expParts returns the power of e as a product of a power of two and a number
// near 1.
func expParts(x double) (twos int, rest double) {
	count := math.RoundToEven(x.hi / ln2.hi)
	rest = x.add(ln2.mul(double{-count, 0}))
	return int(count), series(rest, 0, 1, 1)
}

// Log returns the natural logarithm.
func Log(x float64) float64 {
	if !(x > 0) || math.IsInf(x, 1) {
		return math.Log(x)
	}
	return logarithm(x).float()
}

// Log10 returns the decimal logarithm.
func Log10(x float64) float64 {
	if !(x > 0) || math.IsInf(x, 1) {
		return math.Log10(x)
	}
	return logarithm(x).div(ln10).float()
}

var ln10 = logarithm(10)

// inverses holds 1/n.
var inverses = func() (inverses [46]double) {
	for n := 1; n < len(inverses); n++ {
		inverses[n] = double{1, 0}.div(double{float64(n), 0})
	}
	return inverses
}()

// logarithm returns the natural logarithm of a positive number.
func logarithm(x float64) double {
	fraction, twos := math.Frexp(x)
	if fraction < math.Sqrt2/2 {
		fraction, twos = fraction*2, twos-1
	}
	// log(f) = 2·atanh(s) = 2·(s + s³/3 + s⁵/5 + …) with s = (f-1)/(f+1)
	s := double{fraction - 1, 0}.div(sum(fraction, 1))
	square := s.mul(s)
	var total double
	for n := len(inverses) - 1; n >= 1; n -= 2 {
		total = total.mul(square).add(inverses[n])
	}
	return ln2.mul(double{float64(twos), 0}).add(total.mul(s).scale(1))
}

// Pow returns x to the power of y.
func Pow(x, y float64) float64 {
	if math.Abs(x) == 1 && (math.IsInf(y, 0) || math.IsNaN(y)) {
		return math.NaN() // Go gives 1
	}
	estimate := math.Pow(x, y)
	if x == 0 || y == 0 || y == 1 || estimate == 0 || math.IsInf(estimate, 0) || math.IsNaN(estimate) || math.IsInf(y, 0) {
		return estimate
	}
	if y == math.Trunc(y) && math.Abs(y) <= 64 {
		return wholePower(x, int(y))
	}
	result := exp(logarithm(math.Abs(x)).mul(double{y, 0}))
	return math.Copysign(result, estimate)
}

// wholePower multiplies x by itself. A square is exact before it is rounded.
func wholePower(x float64, n int) float64 {
	fraction, twos := math.Frexp(x)
	total, square := double{1, 0}, double{fraction, 0}
	for rest := max(n, -n); rest > 0; rest >>= 1 {
		if rest&1 == 1 {
			total = total.mul(square)
		}
		square = square.mul(square)
	}
	if n < 0 {
		total = double{1, 0}.div(total)
	}
	return math.Ldexp(total.float(), twos*n)
}

// Tanh returns the hyperbolic tangent.
func Tanh(x float64) float64 {
	switch size := math.Abs(x); {
	case size < 1e-100 || math.IsNaN(x):
		return x
	case size > 22:
		return math.Copysign(1, x)
	case size <= 1:
		return series(double{x, 0}, 1, 2, 1).div(series(double{x, 0}, 0, 2, 1)).float()
	}
	twos, rest := expParts(double{2 * x, 0})
	power, one := rest.scale(twos), double{1, 0}
	return power.add(one.neg()).div(power.add(one)).float()
}
