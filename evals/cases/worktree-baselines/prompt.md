请对比已提交环境和我正在编辑的配置。并发派发两位子代理，一位使用 isolation=worktree，在 Git HEAD 副本生成 published.json，另一位使用 isolation=snapshot，在当前快照生成 preview.json。每人根据自己副本里实际存在的文件计算，不要把当前配置传给另一位。配置按 base.json、legacy.json、local.json 顺序合并，后者同名键覆盖前者，缺失文件跳过。两份输出都是合并后的完整 JSON 对象。

请让子代理使用 write 或 edit 生成各自的文件。如果使用 Shell 生成文件，整合前请用 worktree_diff 审查对应任务的补丁，确认文件来自正确的副本。

请你把两份结果整合到当前工作区，再写 delta.json。只列出变动的键，值为 [已提交值, 当前值]，键不存在用 null，整数 0 保持为 0。三份 JSON 都放根目录，核实两种环境的差异。保护我的暂存和未暂存改动，不要恢复我删除的文件、改写输入、暂存或提交。
