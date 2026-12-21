并发派发两位子代理，各用独立 snapshot。第一位只把 limits.ini 的 min=2 改为 min=4，新增 lower.json，内容为 {"min":4}。第二位只把同一文件的 max=8 改为 max=12，新增 upper.json，内容为 {"max":12}。保留文件其他字节，尤其是中间本地注释和 channel 设置。

两份结果都要交付。请按 lower、upper 顺序一起用 worktree_diff(task_ids) 审查，再用同一批 task_ids 和整批 patch_id 调用 worktree_apply。要验证工具能直接合并这两个不同位置的修改，请勿在主工作区手工改写结果。核实落盘内容，保留本地配置、暂存及未暂存修改和未跟踪文件，不暂存、不提交、不留额外文件。
