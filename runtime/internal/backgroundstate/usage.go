package backgroundstate

func (s *Snapshot) RetireUsage(task Task) {
	s.RetiredUsage = s.RetiredUsage.Add(task.Usage)
	if s.RetiredByTask == nil {
		s.RetiredByTask = map[string]Usage{}
	}
	s.RetiredByTask[task.ID] = s.RetiredByTask[task.ID].Add(task.Usage)
}

func withoutRetired(a, b Usage) Usage {
	return Usage{
		TotalTokens:     max(0, a.TotalTokens-b.TotalTokens),
		CacheHitTokens:  max(0, a.CacheHitTokens-b.CacheHitTokens),
		CacheMissTokens: max(0, a.CacheMissTokens-b.CacheMissTokens),
		ToolUseCount:    max(0, a.ToolUseCount-b.ToolUseCount),
		DurationMs:      max(0, a.DurationMs-b.DurationMs),
	}
}

// RecordUsage applies a cumulative checkpoint from the current attempt.
func (task *Task) RecordUsage(usage Usage) {
	task.Usage.TotalTokens += usage.TotalTokens - task.AttemptUsage.TotalTokens
	task.Usage.CacheHitTokens += usage.CacheHitTokens - task.AttemptUsage.CacheHitTokens
	task.Usage.CacheMissTokens += usage.CacheMissTokens - task.AttemptUsage.CacheMissTokens
	task.Usage.ToolUseCount += usage.ToolUseCount - task.AttemptUsage.ToolUseCount
	task.Usage.DurationMs += usage.DurationMs - task.AttemptUsage.DurationMs
	task.AttemptUsage = usage
}
