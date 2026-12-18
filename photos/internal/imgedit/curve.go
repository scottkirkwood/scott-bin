package imgedit

import (
	"math"
	"sort"
)

// BuildToneLUT builds a 256-entry RGB lookup table combining a monotonic cubic spline
// over control points [(x0,y0), ...] in [0..1] with Brightness (-1..+1) and Contrast (-1..+1).
func BuildToneLUT(brightness, contrast float64, points [][2]float64) (lut [256]uint8, isIdentity bool) {
	pts := normalizeCurvePoints(points)
	curveIdentity := len(pts) == 2 && pts[0][0] == 0 && pts[0][1] == 0 && pts[1][0] == 1 && pts[1][1] == 1
	if curveIdentity && math.Abs(brightness) < 1e-6 && math.Abs(contrast) < 1e-6 {
		for i := 0; i < 256; i++ {
			lut[i] = uint8(i)
		}
		return lut, true
	}

	evalSpline := buildMonotonicSpline(pts)

	// Contrast factor using smooth tangent-like curve around midpoint 0.5.
	c := clampFloat(contrast, -0.95, 0.95)
	cFactor := (1.0 + c) / (1.0 - c)

	for i := 0; i < 256; i++ {
		x := float64(i) / 255.0
		y := evalSpline(x)
		// Apply brightness offset and contrast around 0.5.
		if math.Abs(brightness) >= 1e-6 {
			// Gamma-assisted brightness keeps black=0 and white=1 cleaner while shifting midtones,
			// mixed slightly with linear lift so deep shadows respond predictably.
			gamma := math.Pow(2.0, -brightness*1.25)
			y = 0.8*math.Pow(clampFloat(y, 0, 1), gamma) + 0.2*(y+brightness*0.5)
		}
		if math.Abs(c) >= 1e-6 {
			y = (y-0.5)*cFactor + 0.5
		}
		v := int(math.Round(clampFloat(y, 0, 1) * 255.0))
		if v < 0 {
			v = 0
		} else if v > 255 {
			v = 255
		}
		lut[i] = uint8(v)
	}
	return lut, false
}

func normalizeCurvePoints(points [][2]float64) [][2]float64 {
	if len(points) == 0 {
		return [][2]float64{{0, 0}, {1, 1}}
	}
	cp := make([][2]float64, 0, len(points)+2)
	for _, p := range points {
		cp = append(cp, [2]float64{clampFloat(p[0], 0, 1), clampFloat(p[1], 0, 1)})
	}
	sort.Slice(cp, func(i, j int) bool {
		return cp[i][0] < cp[j][0]
	})

	// Deduplicate points that have nearly identical X coordinates.
	dedup := make([][2]float64, 0, len(cp)+2)
	for _, p := range cp {
		if len(dedup) > 0 && p[0]-dedup[len(dedup)-1][0] < 1e-4 {
			dedup[len(dedup)-1] = p
			continue
		}
		dedup = append(dedup, p)
	}
	if len(dedup) == 0 {
		return [][2]float64{{0, 0}, {1, 1}}
	}
	if dedup[0][0] > 0 {
		dedup = append([][2]float64{{0, dedup[0][1]}}, dedup...)
	}
	if dedup[len(dedup)-1][0] < 1 {
		dedup = append(dedup, [2]float64{1, dedup[len(dedup)-1][1]})
	}
	return dedup
}

// buildMonotonicSpline implements Fritsch-Carlson monotonic cubic Hermite interpolation.
func buildMonotonicSpline(pts [][2]float64) func(float64) float64 {
	n := len(pts)
	if n == 1 {
		y := pts[0][1]
		return func(float64) float64 { return y }
	}
	if n == 2 {
		x0, y0 := pts[0][0], pts[0][1]
		x1, y1 := pts[1][0], pts[1][1]
		dx := x1 - x0
		return func(x float64) float64 {
			if dx <= 0 {
				return y0
			}
			t := clampFloat((x-x0)/dx, 0, 1)
			return y0 + t*(y1-y0)
		}
	}

	dx := make([]float64, n-1)
	dy := make([]float64, n-1)
	sec := make([]float64, n-1)
	for i := 0; i < n-1; i++ {
		dx[i] = pts[i+1][0] - pts[i][0]
		dy[i] = pts[i+1][1] - pts[i][1]
		if dx[i] > 0 {
			sec[i] = dy[i] / dx[i]
		}
	}

	m := make([]float64, n)
	m[0] = sec[0]
	m[n-1] = sec[n-2]
	for i := 1; i < n-1; i++ {
		if sec[i-1]*sec[i] <= 0 {
			m[i] = 0
		} else {
			m[i] = 0.5 * (sec[i-1] + sec[i])
		}
	}

	for i := 0; i < n-1; i++ {
		if math.Abs(sec[i]) < 1e-12 {
			m[i] = 0
			m[i+1] = 0
			continue
		}
		a := m[i] / sec[i]
		b := m[i+1] / sec[i]
		hypot := math.Hypot(a, b)
		if hypot > 3.0 {
			tau := 3.0 / hypot
			m[i] = tau * a * sec[i]
			m[i+1] = tau * b * sec[i]
		}
	}

	return func(x float64) float64 {
		if x <= pts[0][0] {
			return pts[0][1]
		}
		if x >= pts[n-1][0] {
			return pts[n-1][1]
		}
		idx := sort.Search(n-1, func(i int) bool {
			return pts[i+1][0] >= x
		})
		if idx >= n-1 {
			idx = n - 2
		}
		h := dx[idx]
		if h <= 0 {
			return pts[idx][1]
		}
		t := (x - pts[idx][0]) / h
		t2 := t * t
		t3 := t2 * t
		h00 := 2*t3 - 3*t2 + 1
		h10 := t3 - 2*t2 + t
		h01 := -2*t3 + 3*t2
		h11 := t3 - t2
		return h00*pts[idx][1] + h10*h*m[idx] + h01*pts[idx+1][1] + h11*h*m[idx+1]
	}
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
