package assess

import (
	"math"
	"sort"
)

// wilsonZ is the two-sided 95% normal quantile.
const wilsonZ = 1.959963984540054

// Accuracy is pass / (pass + fail); errors are never graded as failures.
func Accuracy(passed, failed int) float64 {
	graded := passed + failed
	if graded == 0 {
		return 0
	}
	return float64(passed) / float64(graded)
}

// WilsonInterval is the 95% Wilson score interval for passed out of passed+failed.
func WilsonInterval(passed, failed int) (low, high float64) {
	n := float64(passed + failed)
	if n == 0 {
		return 0, 1
	}
	p := float64(passed) / n
	z2 := wilsonZ * wilsonZ
	denom := 1 + z2/n
	center := (p + z2/(2*n)) / denom
	half := wilsonZ * math.Sqrt(p*(1-p)/n+z2/(4*n*n)) / denom
	return math.Max(0, center-half), math.Min(1, center+half)
}

// IsIncomplete reports whether errors exceed 10% of all cases, which makes a
// run's accuracy figure unpublished.
func IsIncomplete(errored, total int) bool {
	return total > 0 && errored*10 > total
}

// MedianLatency returns the integer median of positive latencies, or 0 if none.
func MedianLatency(latencies []int64) int64 {
	values := make([]int64, 0, len(latencies))
	for _, ms := range latencies {
		if ms > 0 {
			values = append(values, ms)
		}
	}
	if len(values) == 0 {
		return 0
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	mid := len(values) / 2
	if len(values)%2 == 1 {
		return values[mid]
	}
	return (values[mid-1] + values[mid]) / 2
}
