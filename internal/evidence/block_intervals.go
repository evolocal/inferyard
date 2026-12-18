package evidence

import (
	"math"
	"slices"
)

// BlockIntervalCollector accumulates non-empty streaming output block arrival
// intervals in nanoseconds using compact []uint32 storage (for gaps up to ~4.29s)
// plus a rare []int64 overflow slice for larger gaps, preserving exact
// nanosecond precision for nearest-rank L05 quantile calculation.
type BlockIntervalCollector struct {
	blockCount   int
	firstBlockNS int64
	lastBlockNS  int64
	smallNS      []uint32
	overflowNS   []int64
}

// NewBlockIntervalCollector constructs an empty BlockIntervalCollector.
func NewBlockIntervalCollector() *BlockIntervalCollector {
	return &BlockIntervalCollector{}
}

// Record records the arrival monotonic timestamp (ns) of one non-empty output block.
func (c *BlockIntervalCollector) Record(tsNS int64) {
	if c == nil {
		return
	}
	if c.blockCount == 0 {
		c.firstBlockNS = tsNS
		c.lastBlockNS = tsNS
		c.blockCount = 1
		return
	}
	delta := tsNS - c.lastBlockNS
	if delta < 0 {
		delta = 0
	}
	c.appendDelta(delta)
	c.lastBlockNS = tsNS
	c.blockCount++
}

func (c *BlockIntervalCollector) appendDelta(delta int64) {
	if delta <= math.MaxUint32 {
		c.smallNS = append(c.smallNS, uint32(delta))
	} else {
		c.overflowNS = append(c.overflowNS, delta)
	}
}

// AppendTurn chains a subsequent turn of the same multi-turn request (such as an OS-ops
// episode), inserting the cross-turn interval between the prior turn's last block and
// this turn's first block.
func (c *BlockIntervalCollector) AppendTurn(turn *BlockIntervalCollector) {
	if c == nil || turn == nil || turn.blockCount == 0 {
		return
	}
	if c.blockCount == 0 {
		c.firstBlockNS = turn.firstBlockNS
	} else {
		gap := turn.firstBlockNS - c.lastBlockNS
		if gap < 0 {
			gap = 0
		}
		c.appendDelta(gap)
	}
	c.smallNS = append(c.smallNS, turn.smallNS...)
	c.overflowNS = append(c.overflowNS, turn.overflowNS...)
	c.lastBlockNS = turn.lastBlockNS
	c.blockCount += turn.blockCount
}

// MergeIntervals pools all within-request intervals from other without adding a cross-request gap.
func (c *BlockIntervalCollector) MergeIntervals(other *BlockIntervalCollector) {
	if c == nil || other == nil || other.IntervalCount() == 0 {
		return
	}
	c.smallNS = append(c.smallNS, other.smallNS...)
	c.overflowNS = append(c.overflowNS, other.overflowNS...)
}

// BlockCount returns the total number of non-empty blocks recorded.
func (c *BlockIntervalCollector) BlockCount() int {
	if c == nil {
		return 0
	}
	return c.blockCount
}

// IntervalCount returns the total number of inter-block intervals recorded.
func (c *BlockIntervalCollector) IntervalCount() int {
	if c == nil {
		return 0
	}
	return len(c.smallNS) + len(c.overflowNS)
}

func (c *BlockIntervalCollector) computeQuantiles() (int, any, any, any, any) {
	count := c.IntervalCount()
	if count == 0 {
		return 0, nil, nil, nil, nil
	}
	slices.Sort(c.smallNS)
	slices.Sort(c.overflowNS)
	at := func(idx int) float64 {
		if idx < len(c.smallNS) {
			return float64(c.smallNS[idx]) / 1e6
		}
		return float64(c.overflowNS[idx-len(c.smallNS)]) / 1e6
	}
	minMS := at(0)
	p50Idx := int(math.Ceil(float64(count)*0.5)) - 1
	p50MS := at(p50Idx)
	var p95MS any
	if count >= 20 {
		p95Idx := int(math.Ceil(float64(count)*0.95)) - 1
		p95MS = at(p95Idx)
	}
	maxMS := at(count - 1)
	return count, minMS, p50MS, p95MS, maxMS
}

// RequestSummary computes exact nearest-rank L05 statistics for a single request.
func (c *BlockIntervalCollector) RequestSummary() map[string]any {
	count, minMS, p50MS, p95MS, maxMS := c.computeQuantiles()
	return map[string]any{
		"count":  int64(count),
		"min_ms": minMS,
		"p50_ms": p50MS,
		"p95_ms": p95MS,
		"max_ms": maxMS,
	}
}

// PooledSummary computes exact nearest-rank pooled L05 statistics for a trial.
func (c *BlockIntervalCollector) PooledSummary(requestCount int) map[string]any {
	count, minMS, p50MS, p95MS, maxMS := c.computeQuantiles()
	return map[string]any{
		"interval_count": int64(count),
		"request_count":  int64(requestCount),
		"min_ms":         minMS,
		"p50_ms":         p50MS,
		"p95_ms":         p95MS,
		"max_ms":         maxMS,
	}
}

// Reset releases the underlying interval slices so memory can be reclaimed immediately.
func (c *BlockIntervalCollector) Reset() {
	if c == nil {
		return
	}
	c.blockCount = 0
	c.firstBlockNS = 0
	c.lastBlockNS = 0
	c.smallNS = nil
	c.overflowNS = nil
}

func validateOrderedBlockQuantiles(count int64, m map[string]any) bool {
	if count == 0 {
		return m["min_ms"] == nil && m["p50_ms"] == nil && m["p95_ms"] == nil && m["max_ms"] == nil
	}
	minV, okMin := asFloat64(m["min_ms"])
	p50V, okP50 := asFloat64(m["p50_ms"])
	maxV, okMax := asFloat64(m["max_ms"])
	if !okMin || !okP50 || !okMax || minV < 0 || p50V < minV || maxV < p50V {
		return false
	}
	if count < 20 {
		return m["p95_ms"] == nil
	}
	p95V, okP95 := asFloat64(m["p95_ms"])
	return okP95 && p95V >= p50V && p95V <= maxV
}

func validateRequestBlockIntervals(raw any) error {
	m, ok := asMap(raw)
	if !ok || len(m) != 5 {
		return NewEvidenceError("invalid_event")
	}
	for _, k := range []string{"count", "min_ms", "p50_ms", "p95_ms", "max_ms"} {
		if _, exists := m[k]; !exists {
			return NewEvidenceError("invalid_event")
		}
	}
	count, okCnt := asNonNegInt(m["count"])
	if !okCnt || !validateOrderedBlockQuantiles(count, m) {
		return NewEvidenceError("invalid_event")
	}
	return nil
}

func validateBlockIntervalsSummaryPayload(m map[string]any) error {
	if len(m) != 6 {
		return NewEvidenceError("invalid_observation_record")
	}
	for _, k := range []string{"interval_count", "request_count", "min_ms", "p50_ms", "p95_ms", "max_ms"} {
		if _, exists := m[k]; !exists {
			return NewEvidenceError("invalid_observation_record")
		}
	}
	count, okCnt := asNonNegInt(m["interval_count"])
	reqCnt, okReq := asNonNegInt(m["request_count"])
	if !okCnt || !okReq || (count == 0 && reqCnt != 0) || (count > 0 && reqCnt == 0) {
		return NewEvidenceError("invalid_observation_record")
	}
	if !validateOrderedBlockQuantiles(count, m) {
		return NewEvidenceError("invalid_observation_record")
	}
	return nil
}
