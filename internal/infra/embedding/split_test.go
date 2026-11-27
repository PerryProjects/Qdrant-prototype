package embedding

import (
	"reflect"
	"testing"
)

func TestSplitRanges(t *testing.T) {
	for name, tc := range map[string]struct {
		sizes    []int
		maxItems int
		maxBytes int64
		want     [][2]int
	}{
		"fits in one":          {[]int{1, 1, 1}, 10, 100, [][2]int{{0, 3}}},
		"item limit":           {[]int{1, 1, 1, 1, 1}, 2, 100, [][2]int{{0, 2}, {2, 4}, {4, 5}}},
		"byte limit":           {[]int{60, 60, 10}, 10, 100, [][2]int{{0, 1}, {1, 3}}},
		"oversized item alone": {[]int{5, 500, 5}, 10, 100, [][2]int{{0, 1}, {1, 2}, {2, 3}}},
		"single":               {[]int{7}, 3, 100, [][2]int{{0, 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := splitRanges(tc.sizes, tc.maxItems, tc.maxBytes); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
