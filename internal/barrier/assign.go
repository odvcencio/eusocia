package barrier

func assign(n, m int, edges [][2]int) []int {
	head := make([]int, n+m)
	for i := range head {
		head[i] = -1
	}
	next := make([]int, len(edges))
	for i, e := range edges {
		next[i] = head[e[0]]
		head[e[0]] = i
	}

	ans := make([]int, n)
	queue := make([]int, n)

	// Descending stages ensure the first stage reaching a step is its maximum.
	for stage := m; stage > 0; stage-- {
		child := n + stage - 1
		headQueue, tailQueue := 0, 0

		for edge := head[child]; edge != -1; edge = next[edge] {
			to := edges[edge][1]
			if ans[to] == 0 {
				ans[to] = stage
				queue[tailQueue] = to
				tailQueue++
			}
		}

		for headQueue < tailQueue {
			step := queue[headQueue]
			headQueue++
			for edge := head[step]; edge != -1; edge = next[edge] {
				to := edges[edge][1]
				if ans[to] == 0 {
					ans[to] = stage
					queue[tailQueue] = to
					tailQueue++
				}
			}
		}
	}

	return ans
}
