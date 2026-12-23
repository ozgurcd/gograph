package parallel

import "testing"

func TestForCallsEveryIndexOnce(t *testing.T) {
	for _, n := range []int{0, 1, 7, 1000} {
		calls := make([]int, n)
		For(n, func(index int) { calls[index]++ })
		for index, count := range calls {
			if count != 1 {
				t.Fatalf("n=%d: index %d called %d times", n, index, count)
			}
		}
	}
}
