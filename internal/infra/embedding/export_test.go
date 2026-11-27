package embedding

// SplitRanges exposes splitRanges to the external tests.
func SplitRanges(sizes []int, maxItems int, maxBytes int64) [][2]int {
	return splitRanges(sizes, maxItems, maxBytes)
}
