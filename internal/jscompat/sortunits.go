package jscompat

import "sort"

func CompareUnits(a, b string) bool {
	ua, ub := Units(a), Units(b)
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}

func SortUnits(values []string) {
	sort.SliceStable(values, func(i, j int) bool { return CompareUnits(values[i], values[j]) })
}
