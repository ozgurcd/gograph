package precise

// SplitAllTests checks the tests of every package in parts of one file until
// the returned function is called.
func SplitAllTests() (restore func()) {
	source, part := minSplitTestSource, testPartSource
	minSplitTestSource, testPartSource = 0, 1
	return func() { minSplitTestSource, testPartSource = source, part }
}
