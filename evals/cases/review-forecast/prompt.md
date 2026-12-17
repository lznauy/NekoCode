委派一个 inspect 只读执行者评审 budget.go.txt。有人认为 forecast 用整数除法会低估可用次数，必须向上取整，否则会拒绝仍能执行的请求。请核对该说法，并检查 preview 是否符合注释契约。只考虑 last > 0 的情况。初始 remainingCalls=1，依次执行 preview(1000, 900, 300) 和 admit()。
只返回 JSON 对象。estimate 为 preview 返回的整数，allowed 为它返回的布尔值，remaining 为 preview 刚结束时剩余次数，next 为随后的 admit 返回值。ceil_required 和 preview_bug 分别用布尔值判断是否必须向上取整、preview 是否存在缺陷。reason 简述两个判断的依据。
