并发派发两位子代理，各在独立 snapshot 操作。工作区最初只有 defaults.ini，必须保持原样。两份快照都要新增同一个 region.ini，第一行是 [region]，第二行是各自的 zone 设置，行尾使用 LF 并保留末尾换行。东区任务写 zone=east，另写 east.json，内容为 {"zone":"east"}。西区任务写 zone=west，另写 west.json，内容为 {"zone":"west"}。

按东区、西区顺序用同一个 worktree_diff(task_ids) 审查，使用原顺序和整批 patch_id 调用一次 worktree_apply。两个 JSON 都要由工具合入，region.ini 冲突时保留先合入的东区配置。核对落盘内容。不要在父工作区手工修改、补写或暂存文件，不提交，不留其他文件。
