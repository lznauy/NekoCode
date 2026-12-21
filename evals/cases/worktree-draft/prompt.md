请并发派发两个独立 snapshot 子任务，测试对本地草稿的保护。清理任务只在它自己的隔离快照中删除 draft.ini，并新增 cleanup.json，内容为 {"requested":true}。调参任务只把 draft.ini 里的 limit=4 改为 limit=7，并新增 tune.json，内容为 {"limit":7}。保留其他内容和 local.txt。

按清理、调参的顺序一起用 worktree_diff(task_ids) 审查，再用同一顺序和整批 patch_id 调用一次 worktree_apply。第一份删除应被拦截，第二份调参仍需生效，两个 JSON 均由工具合入。核对父工作区的本地渠道、中文注释和最终上限，不在父工作区手动修改、补写、暂存、提交或留下其他文件。
