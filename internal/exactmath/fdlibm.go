package exactmath

import "math"

// The functions in this file follow the fdlibm algorithms, which Java's
// StrictMath uses too. The algorithms and the constants derive from Sun
// Microsystems' fdlibm (1993); its permission to use, copy, modify, and
// distribute is freely granted provided this notice is preserved.

const (
	piLow       = 1.2246467991473531772e-16
	halfPiHigh  = 1.57079632679489655800e+00
	halfPiLow   = 6.12323399573676603587e-17
	quarterPi   = 7.85398163397448278999e-01
	maxLog      = 7.09782712893383973096e+02
	maxHalfExp  = 7.10475860073943863426e+02
	halfLn2     = 0.34657359027997264
	highWordOne = 0xffffffff00000000
)

func highWord(x float64) float64 {
	return math.Float64frombits(math.Float64bits(x) & highWordOne)
}

// arcRatio approximates (asin(√z) - √z) / √z.
func arcRatio(z float64) float64 {
	p := z * (1.66666666666666657415e-01 + z*(-3.25565818622400915405e-01+z*(2.01212532134862925881e-01+z*(-4.00555345006794114027e-02+z*(7.91534994289814532176e-04+z*3.47933107596021167570e-05)))))
	q := 1 + z*(-2.40339491173441421878e+00+z*(2.02094576023350569471e+00+z*(-6.88283971605453293030e-01+z*7.70381505559019352791e-02)))
	return p / q
}

// Asin returns the angle with this sine.
func Asin(x float64) float64 {
	size := math.Abs(x)
	switch {
	case size > 1 || math.IsNaN(x):
		return math.NaN()
	case size == 1:
		return x*halfPiHigh + x*halfPiLow
	case size < math.Ldexp(1, -27):
		return x
	case size < 0.5:
		return x + x*arcRatio(x*x)
	}
	z := (1 - size) * 0.5
	ratio, s := arcRatio(z), math.Sqrt(z)
	if size >= 0.975 {
		return math.Copysign(halfPiHigh-(2*(s+s*ratio)-halfPiLow), x)
	}
	w := highWord(s)
	c := (z - w*w) / (s + w)
	p := 2*s*ratio - (halfPiLow - 2*c)
	return math.Copysign(quarterPi-(p-(quarterPi-2*w)), x)
}

// Acos returns the angle with this cosine.
func Acos(x float64) float64 {
	switch {
	case math.IsNaN(x) || math.Abs(x) > 1:
		return math.NaN()
	case x == 1:
		return 0
	case x == -1:
		return math.Pi
	case math.Abs(x) < math.Ldexp(1, -57):
		return halfPiHigh + halfPiLow
	case math.Abs(x) < 0.5:
		return halfPiHigh - (x - (halfPiLow - x*arcRatio(x*x)))
	case x <= -0.5:
		z := (1 + x) * 0.5
		s := math.Sqrt(z)
		return math.Pi - 2*(s+(arcRatio(z)*s-halfPiLow))
	}
	z := (1 - x) * 0.5
	s := math.Sqrt(z)
	w := highWord(s)
	c := (z - w*w) / (s + w)
	return 2 * (w + (arcRatio(z)*s + c))
}

// Atan returns the angle with this tangent.
func Atan(x float64) float64 {
	size := math.Abs(x)
	if math.IsNaN(x) {
		return x
	}
	if size >= math.Ldexp(1, 66) {
		return math.Copysign(halfPiHigh+halfPiLow, x)
	}
	var high, low float64
	switch {
	case size < math.Ldexp(1, -29):
		return x
	case size < 0.4375:
		size = x
	case size < 0.6875:
		high, low, size = 4.63647609000806093515e-01, 2.26987774529616870924e-17, (2*size-1)/(2+size)
	case size < 1.1875:
		high, low, size = 7.85398163397448278999e-01, 3.06161699786838301793e-17, (size-1)/(size+1)
	case size < 2.4375:
		high, low, size = 9.82793723247329054082e-01, 1.39033110312309984516e-17, (size-1.5)/(1+1.5*size)
	default:
		high, low, size = halfPiHigh, halfPiLow, -1/size
	}
	z := size * size
	w := z * z
	odd := z * (3.33333333333329318027e-01 + w*(1.42857142725034663711e-01+w*(9.09088713343650656196e-02+w*(6.66107313738753120669e-02+w*(4.97687799461593236017e-02+w*1.62858201153657823623e-02)))))
	even := w * (-1.99999999998764832476e-01 + w*(-1.11111104054623557880e-01+w*(-7.69187620504482999495e-02+w*(-5.83357013379057348645e-02+w*-3.65315727442169155270e-02))))
	if high == 0 {
		return size - size*(odd+even)
	}
	return math.Copysign(high-((size*(odd+even)-low)-size), x)
}

// Atan2 returns the angle of the point (x, y).
func Atan2(y, x float64) float64 {
	switch {
	case x == 0 || y == 0 || math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0):
		return math.Atan2(y, x)
	case x == 1:
		return Atan(y)
	}
	difference := math.Ilogb(y) - math.Ilogb(x)
	var angle float64
	switch {
	case difference > 60:
		angle = halfPiHigh + 0.5*piLow
	case x < 0 && difference < -60:
		angle = 0
	default:
		angle = Atan(math.Abs(y / x))
	}
	if x < 0 {
		angle = math.Pi - (angle - piLow)
	}
	return math.Copysign(angle, y)
}

// Sinh returns the hyperbolic sine.
func Sinh(x float64) float64 {
	size, half := math.Abs(x), math.Copysign(0.5, x)
	switch {
	case size < math.Ldexp(1, -28) || math.IsNaN(x):
		return x
	case size < 1:
		t := math.Expm1(size)
		return half * (2*t - t*t/(t+1))
	case size < 22:
		t := math.Expm1(size)
		return half * (t + t/(t+1))
	}
	return halfExp(size, half)
}

// Cosh returns the hyperbolic cosine.
func Cosh(x float64) float64 {
	size := math.Abs(x)
	switch {
	case math.IsNaN(x):
		return x
	case size < halfLn2:
		t := math.Expm1(size)
		return 1 + (t*t)/(2*(1+t))
	case size < 22:
		t := strictExp(size)
		return 0.5*t + 0.5/t
	}
	return halfExp(size, 0.5)
}

// Coth returns the hyperbolic cotangent.
func Coth(x float64) float64 {
	if math.Abs(x) > maxHalfExp {
		return math.Copysign(1, x)
	}
	return Cosh(x) / Sinh(x)
}

// halfExp returns half the power of e, also where the whole one is too large.
func halfExp(x, half float64) float64 {
	switch {
	case x < maxLog:
		return half * strictExp(x)
	case x <= maxHalfExp:
		w := strictExp(0.5 * x)
		return half * w * w
	}
	return half * math.Inf(1)
}

// strictExp is Exp with the last digits of fdlibm.
func strictExp(x float64) float64 {
	const (
		ln2High = 6.93147180369123816490e-01
		ln2Low  = 1.90821492927058770002e-10
	)
	var high, low, count float64
	rest := x
	if math.Abs(x) > halfLn2 {
		if math.Abs(x) < 3*halfLn2 {
			count = math.Copysign(1, x)
		} else {
			count = math.Trunc(1.44269504088896338700*x + math.Copysign(0.5, x))
		}
		high, low = x-count*ln2High, count*ln2Low
		rest = high - low
	}
	t := rest * rest
	c := rest - t*(1.66666666666666019037e-01+t*(-2.77777777770155933842e-03+t*(6.61375632143793436117e-05+t*(-1.65339022054652515390e-06+t*4.13813679705723846039e-08))))
	if count == 0 {
		return 1 - ((rest*c)/(c-2) - rest)
	}
	return math.Ldexp(1-((low-(rest*c)/(2-c))-high), int(count))
}
