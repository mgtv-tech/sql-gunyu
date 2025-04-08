package util

func Range(count int, action func(i int) (stop bool)) {
	for i := 0; i < count; i++ {
		if action(i) {
			return
		}
	}
}

func EachForGet[T any, R any](slice []T, get func(i int) R) []R {
	if len(slice) == 0 {
		return nil
	}
	res := make([]R, len(slice))
	for i := range slice {
		res[i] = get(i)
	}
	return res
}

func EachDo[T any](slice []T, do func(T)) {
	if len(slice) == 0 {
		return
	}
	for _, e := range slice {
		do(e)
	}
}

func Foreach[T any](slice []T, fn func(i int) bool) {
	for i := range slice {
		if fn(i) {
			return
		}
	}
}

func ForeachReverse[T any](slice []T, fn func(i int) bool) {
	for i := len(slice) - 1; i >= 0; i-- {
		if fn(i) {
			return
		}
	}
}

func Filter[T any](slice []T, filter func(i int) bool) []T {
	if len(slice) == 0 {
		return nil
	}
	res := make([]T, 0)
	for i := range slice {
		if filter(i) {
			res = append(res, slice[i])
		}
	}
	return res
}

func Permute[T any](nums []T) [][]T {
	if len(nums) == 0 {
		return [][]T{{}}
	}

	var res [][]T
	for i, num := range nums {
		for _, p := range Permute(append(append([]T{}, nums[:i]...), nums[i+1:]...)) {
			res = append(res, append([]T{num}, p...))
		}
	}
	return res
}

func factorial(n int) int {
	if n <= 1 {
		return 1
	}
	return n * factorial(n-1)
}

// P(n,k) = n!/(n-k)!
func permutationValue(n, k int) int {
	if k < 0 || k > n {
		return 0
	}
	return factorial(n) / factorial(n-k)
}
