package embedding_test

import (
	"reflect"
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/infra/embedding"
)

func TestSplitRanges(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			if got := embedding.SplitRanges(tc.sizes, tc.maxItems, tc.maxBytes); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
