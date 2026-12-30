package remotenode

import "slices"

type liveQueuedEvt struct {
	typ     string
	payload map[string]any
}

func enqueueLiveTrackerEvent(queue []liveQueuedEvt, maxQueue int, eventType string, payload map[string]any) []liveQueuedEvt {
	if len(queue) < maxQueue {
		return append(queue, liveQueuedEvt{eventType, payload})
	}
	if eventType == "memory_sample" {
		return queue
	}
	dropIdx := slices.IndexFunc(queue, func(e liveQueuedEvt) bool { return e.typ == "memory_sample" })
	if dropIdx < 0 {
		dropIdx = slices.IndexFunc(queue, func(e liveQueuedEvt) bool { return e.typ != "run_created" })
	}
	if dropIdx >= 0 {
		copy(queue[dropIdx:], queue[dropIdx+1:])
		queue[len(queue)-1] = liveQueuedEvt{eventType, payload}
	}
	return queue
}
