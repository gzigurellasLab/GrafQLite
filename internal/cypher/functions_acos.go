package cypher

import "math"

// This is the fdlibm IEEE-754 acos reduction used by Java's StrictMath. The
// algorithm and coefficient constants derive from Sun Microsystems' fdlibm
// e_acos.c (1993); its permission to use, copy, modify, and distribute is
// freely granted provided this notice is preserved.
func neo4jAcos(x float64) float64 {
	const (
		pi     = 3.14159265358979311600e+00
		pio2Hi = 1.57079632679489655800e+00
		pio2Lo = 6.12323399573676603587e-17
		pS0    = 1.66666666666666657415e-01
		pS1    = -3.25565818622400915405e-01
		pS2    = 2.01212532134862925881e-01
		pS3    = -4.00555345006794114027e-02
		pS4    = 7.91534994289814532176e-04
		pS5    = 3.47933107596021167570e-05
		qS1    = -2.40339491173441421878e+00
		qS2    = 2.02094576023350569471e+00
		qS3    = -6.88283971605453293030e-01
		qS4    = 7.70381505559019352791e-02
	)
	if math.IsNaN(x) || x < -1 || x > 1 {
		return math.NaN()
	}
	if x == 1 {
		return 0
	}
	if x == -1 {
		return pi + 2*pio2Lo
	}
	if math.Abs(x) < 0.5 {
		if math.Abs(x) < math.Ldexp(1, -57) {
			return pio2Hi + pio2Lo
		}
		z := x * x
		p := z * (pS0 + z*(pS1+z*(pS2+z*(pS3+z*(pS4+z*pS5)))))
		q := 1 + z*(qS1+z*(qS2+z*(qS3+z*qS4)))
		r := p / q
		return pio2Hi - (x - (pio2Lo - x*r))
	}
	if x <= -0.5 {
		z := (1 + x) * 0.5
		p := z * (pS0 + z*(pS1+z*(pS2+z*(pS3+z*(pS4+z*pS5)))))
		q := 1 + z*(qS1+z*(qS2+z*(qS3+z*qS4)))
		s := math.Sqrt(z)
		r := p / q
		w := r*s - pio2Lo
		return pi - 2*(s+w)
	}
	z := (1 - x) * 0.5
	s := math.Sqrt(z)
	df := math.Float64frombits(math.Float64bits(s) & 0xffffffff00000000)
	c := (z - df*df) / (s + df)
	p := z * (pS0 + z*(pS1+z*(pS2+z*(pS3+z*(pS4+z*pS5)))))
	q := 1 + z*(qS1+z*(qS2+z*(qS3+z*qS4)))
	r := p / q
	w := r*s + c
	return 2 * (df + w)
}
