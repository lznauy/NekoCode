package task

import "encoding/json"

// fitPage tries the complete page first, since a final page can omit its
// continuation. Shorter pages must advance by at least one item or rune.
// Only the returned page may publish a cursor or change the reader cache.
func fitPage[T any](count, budget int, build func(int) T) (best T, data []byte, err error) {
	for low, high, n := 1, count, count; ; n = low + (high-low)/2 {
		page := build(n)
		raw, err := json.Marshal(page)
		if err != nil {
			return best, nil, err
		}
		if len(raw) <= budget {
			best, data = page, raw
			low = n + 1
		} else {
			high = n - 1
		}
		if low > high {
			return best, data, nil
		}
	}
}
