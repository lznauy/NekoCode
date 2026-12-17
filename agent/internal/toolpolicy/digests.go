package toolpolicy

// Digests retains the last value per key, evicting keys in insertion order.
// A caller uses one fixed limit for the life of a window.
type Digests[K comparable] struct {
	values map[K]string
	keys   []K
	oldest int
}

func (d *Digests[K]) Len() int { return len(d.keys) }

// Remember reports whether the value is new or changed.
func (d *Digests[K]) Remember(key K, value string, limit int) bool {
	if prev, ok := d.values[key]; ok {
		if prev == value {
			return false
		}
	} else if len(d.keys) == limit {
		delete(d.values, d.keys[d.oldest])
		d.keys[d.oldest] = key
		d.oldest = (d.oldest + 1) % limit
	} else {
		if d.values == nil {
			d.values = make(map[K]string)
		}
		d.keys = append(d.keys, key)
	}
	d.values[key] = value
	return true
}
