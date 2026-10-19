package vp9_stats

type sequenceSet struct {
	first  uint16
	count  uint32
	sparse map[uint16]struct{}
}

func (set *sequenceSet) add(sequence uint16) bool {
	if set.sparse != nil {
		if _, exists := set.sparse[sequence]; exists {
			return false
		}
		set.sparse[sequence] = struct{}{}
		set.count++
		return true
	}
	if set.count == 0 {
		set.first = sequence
		set.count = 1
		return true
	}
	offset := uint32(uint16(sequence - set.first))
	if offset < set.count {
		return false
	}
	if offset == set.count {
		set.count++
		return true
	}
	if sequence == set.first-1 {
		set.first = sequence
		set.count++
		return true
	}
	set.sparse = make(map[uint16]struct{}, int(set.count)+1)
	for i := uint32(0); i < set.count; i++ {
		set.sparse[set.first+uint16(i)] = struct{}{}
	}
	set.sparse[sequence] = struct{}{}
	set.count++
	return true
}

func (set *sequenceSet) len() int {
	return int(set.count)
}
