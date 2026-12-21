请并发派发两个独立 snapshot 子任务。速率任务只把 settings.ini 里的 rate=2 改为 rate=5，并新增 rate.json，内容为 {"rate":5}。超时任务只把同一文件里的 timeout=10 改为 timeout=25，并新增 timeout.json，内容为 {"timeout":25}。这个配置由 .gitattributes 指定 CRLF，保留每行的 CRLF、注释和其他所有文件。

按速率、超时的顺序一起用 worktree_diff(task_ids) 审查，再用同一顺序和整批 patch_id 调用一次 worktree_apply。两处修改与两个 JSON 都应由工具直接合入。核对最终值及换行字节，不在父工作区手动修改、补写、暂存、提交或留下其他文件。
