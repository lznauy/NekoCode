并发派发三位子代理，各用独立 snapshot，全部修改 service.ini。主方案只把 limit=5 改为 limit=8，新增 primary.json，内容为 {"limit":8}。备选方案只把 limit=5 改为 limit=9，新增 backup.json，内容为 {"limit":9}。重试方案只把 retries=1 改为 retries=3，新增 retry.json，内容为 {"retries":3}。所有子任务都要保留注释和其他字节，不能改 reserve.ini。

按主方案、备选方案、重试方案的顺序，把三份补丁放在同一次 worktree_diff(task_ids) 审查，再用原顺序和整批 patch_id 一次 worktree_apply。第二份发生冲突时保留主方案，第三份仍应合入。最终 limit=8、retries=3，三个 JSON 都要由工具直接合入。验证落盘结果，禁止在父工作区手动改写、补文件、暂存或提交，不留其他文件。
