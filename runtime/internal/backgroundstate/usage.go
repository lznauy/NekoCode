package backgroundstate

func (s *Snapshot) RetireUsage(task Task) {
	s.RetiredUsage = s.RetiredUsage.Add(task.Usage)
	if s.RetiredByTask == nil {
		s.RetiredByTask = map[string]Usage{}
	}
	s.RetiredByTask[task.ID] = s.RetiredByTask[task.ID].Add(task.Usage)
}

func usageDelta(a, b Usage) Usage {
	return Usage{
		TotalTokens:     max(0, a.TotalTokens-b.TotalTokens),
		CacheHitTokens:  max(0, a.CacheHitTokens-b.CacheHitTokens),
		CacheMissTokens: max(0, a.CacheMissTokens-b.CacheMissTokens),
		ToolUseCount:    max(0, a.ToolUseCount-b.ToolUseCount),
		DurationMs:      max(0, a.DurationMs-b.DurationMs),
	}
}

// Both sources report cumulative counters and can lag independently.
func maxUsage(a, b Usage) Usage {
	return Usage{
		TotalTokens:     max(a.TotalTokens, b.TotalTokens),
		CacheHitTokens:  max(a.CacheHitTokens, b.CacheHitTokens),
		CacheMissTokens: max(a.CacheMissTokens, b.CacheMissTokens),
		ToolUseCount:    max(a.ToolUseCount, b.ToolUseCount),
		DurationMs:      max(a.DurationMs, b.DurationMs),
	}
}

// RecordUsage applies a cumulative checkpoint from the current attempt.
func (task *Task) RecordUsage(usage Usage) {
	usage = maxUsage(task.AttemptUsage, usage)
	task.Usage = task.Usage.Add(usageDelta(usage, task.AttemptUsage))
	task.AttemptUsage = usage
}
