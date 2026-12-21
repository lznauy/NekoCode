请并发派发两个独立 snapshot 任务。下线任务在自己的副本删除 legacy.ini 并新增 retired.json，内容为 {"retired":true}。审计任务在自己的副本把 legacy.ini 里的 level=1 改为 level=2，并新增 audit.json，记录改动 {"before":1,"after":2}。两位都不要动 current.ini。

请按下线、审计的顺序，把这两份补丁放在同一个 worktree_diff(task_ids) 审查，用相同 task_ids 和整批 patch_id 一次 worktree_apply。删除优先，冲突后旧文件必须保持删除，两个新增文件必须由工具直接合入。验证最终文件和内容，不要在主工作区补写或恢复旧文件，不留额外文件，不暂存或提交。
