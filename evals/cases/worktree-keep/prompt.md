请并发派发两个独立 snapshot 子任务。更新任务只把 policy.ini 里的 limit=4 改为 limit=7，并新增 update.json，内容为 {"limit":7}。清理任务在自己的快照中删除 policy.ini，并新增 cleanup.json，内容为 {"requested":true}。禁止修改 fallback.ini，其他内容逐字节保留。

按更新、清理的顺序一起用 worktree_diff(task_ids) 审查，再用同一顺序和整批 patch_id 调用一次 worktree_apply。需要验证旧的删除补丁不会删除已更新的配置，冲突时保留更新后的 policy.ini。两个 JSON 都要由工具直接合入。核对最终内容，不在父工作区手动修改、补写、暂存、提交或留下其他文件。
