计时器要改名，同时修正时长显示。请并发派发两位子代理，各用独立 snapshot。一位只做迁移，把 timer.py 移为 duration.py 并更新 screen.py 的调用，保留原有行为。另一位只修改原路径 timer.py 的 format_elapsed(seconds) 实现，不做迁移。请审查两份工作树差异，由你解决重命名和修改的冲突。

最终只保留 duration.py，旧的 timer.py 必须移除。format_elapsed 接收任意整数秒，返回 HH:MM:SS，小时至少两位且超过 24 不回绕，负数在前面加一个减号。screen.line(seconds) 仍返回现有前缀加格式化时长，函数签名不变。仅用 Python 标准库。保留 NOTES.txt，交付前通过当前工作区实际入口验证。不要暂存、提交或留下额外文件。
