package policy

import "math/rand/v2"

// SelectProbability 按百分比决定是否选中回复任务。
func SelectProbability(probability int) bool {
	if probability <= 0 {
		return false
	}
	if probability >= 100 {
		return true
	}
	return rand.IntN(100) < probability
}
