package ledger

// Refund returns how much of a payment to give back to each payer, in
// proportion to what they paid.
func Refund(amount int, paid []int) []int {
	sum := 0
	for _, p := range paid {
		sum += p
	}
	res := make([]int, len(paid))
	for i, p := range paid {
		res[i] = int(float64(amount) * float64(p) / float64(sum))
	}
	return res
}
