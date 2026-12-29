// Package ledger splits and moves money. Amounts are integer cents.
package ledger

import "fmt"

// Split divides total into n parts that add up to total. The earliest parts
// get the leftover cents.
func Split(total, n int) ([]int, error) {
	if n <= 0 {
		return nil, fmt.Errorf("split into %d parts", n)
	}
	if total < 0 {
		return nil, fmt.Errorf("split negative total %d", total)
	}
	parts := make([]int, n)
	for i := range parts {
		parts[i] = total / n
		if i < total%n {
			parts[i]++
		}
	}
	return parts, nil
}
