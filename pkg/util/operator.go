package util

func Ternary[T any](condition bool, trueValue, falseValue T) T {
	if condition {
		return trueValue
	}
	return falseValue
}

func MaxFn[T any](aIsLarger func(current, max T) bool, args ...T) T {
	if len(args) == 0 {
		var zero T
		return zero
	}

	max := args[0]
	for _, arg := range args[1:] {
		if aIsLarger(arg, max) {
			max = arg
		}
	}

	return max
}
