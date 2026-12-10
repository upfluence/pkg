package slices

// GroupBy groups the values of a slice by the key derived from each value.
// The relative order of values within a group is preserved.
func GroupBy[V any, K comparable](ss []V, fn func(V) K) map[K][]V {
	var res = make(map[K][]V)

	for _, v := range ss {
		k := fn(v)
		res[k] = append(res[k], v)
	}

	return res
}
