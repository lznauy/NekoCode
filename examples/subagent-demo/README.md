# 只读审查角色

在仓库根目录运行 `nekocode-tui --role examples/subagent-demo/reviewer/role.yaml` 可直接使用这个角色。它使用 `read`、`grep`、`glob` 和内置的 `check` Skill。

要让子 Agent 使用同一角色，先将本例的 `reviewer/` 目录复制到目标项目的 `.nekocode/roles/`，使清单位于 `.nekocode/roles/reviewer/role.yaml`。在目标项目根目录运行：

```sh
nekocode-tui role list
nekocode-tui role inspect project/reviewer --as main
nekocode-tui role inspect project/reviewer --as delegated
```

两次检查都应列出 `read`、`grep`、`glob` 和始终加载的 `builtin/check`。受托入口还会列出提交结果用的 `nekocode_submit_result`。在已经打开的默认 Standard 会话里执行 `/workspace reload`，然后输入“请委托 project/reviewer 审查 README.md，说明发现的问题和对应位置”。
