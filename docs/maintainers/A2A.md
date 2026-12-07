# 维护 A2A 适配器

[English](A2A.en.md)

[daemon](../../cmd/daemon/a2a.go) 挂载并保护路由。[适配器](../../runtime/a2aapi) 管理 Task → Run、Context → Session 映射、事件投影和有界存储。对外请求格式见[客户端协议](../developers/A2A.md)。

## 会话与交互交接

通过 Runtime 原子选择会话并启动运行。清理时恢复原会话（空草稿用 `CaptureDraft`）。已提交的恢复错误应保留当前选择，只有未提交的失败可尝试新会话。完全失败时阻止新运行，直至显式选择会话。通过 `WaitRun` 屏障后再读取尾部告警。

`INPUT_REQUIRED` 后由 monitor 跟踪其他入口的回复。新的发送或取消请求先暂停并等待 monitor 退出，只释放自己的预约。按交互 ID 顺序处理并发问题。订阅先获取变更通知通道再读快照，保留 entry 引用直到终态；断开订阅只结束该订阅。

## 保留与清理

- Task 最多 256 个，先淘汰最旧终态。每项最多 100 条历史消息、16 MiB，总存储 64 MiB。先裁剪可舍弃的历史，仍超限则写入最小失败记录并取消运行。
- Context 最多 64 个，淘汰不活跃且未占当前会话的最旧项。达到 128 轮或 1 MiB 输入时可轮换会话。待删除会话限 64 个，启动前重试；达上限时拒绝新建。
- 验证已提交与未提交的恢复错误、跨入口审批、重复回复、存储失败、取消订阅和淘汰后投递。`assistant_reset` 替换原产物，即使之后没有 delta，也要交付确认输出。

```sh
go test -race ./runtime/... ./cmd/daemon
go vet ./runtime/... ./cmd/daemon
```
