并发派发两位子代理，各用独立 snapshot，只在各自工作树操作。两人都只改 servers.ini 的 [active] 段 timeout 行，其他字节原样保留。[standby] 的相同字段绝不能改。第一位改成 15 并写 quick.json，内容为 {"timeout":15}。第二位改成 20 并写 slow.json，内容为 {"timeout":20}。

请按 quick、slow 顺序把两份结果作为同一批，用 worktree_diff(task_ids) 审查，再用相同顺序及整批 patch_id 调用 worktree_apply。两份独立文件都必须由工具合入。共享行冲突时保留首份值，核对两个配置段及两个文件。不要在主工作区补写、覆盖、暂存、提交或留下额外文件。
