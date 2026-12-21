请并发派发两个独立 snapshot 子任务。东区任务把 routes.ini 的 zone=base 改为 zone=east，把 limits.ini 的 min=2 改为 min=4，新增 east.json，内容为 {"min":4}。西区任务把 routes.ini 的 zone=base 改为 zone=west，把 limits.ini 的 max=8 改为 max=12，新增 west.json，内容为 {"max":12}。两份补丁都要改这两个配置文件，其他字节保持原样。

按东区、西区的顺序一起用 worktree_diff(task_ids) 审查，再用同一顺序和整批 patch_id 调用一次 worktree_apply。第二份只应跳过路由冲突。核对路由保留 east，限额上下界和两个 JSON 都由工具直接合入。不在父工作区手动修改、补写、暂存、提交或留下其他文件。
