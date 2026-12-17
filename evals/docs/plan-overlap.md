# Super Agent 同会话双计划对照

2026-12-14，**保留原提示**。只从 [Super Agent 模式提示](../../agent/mode/super_agent.md)删去 `Wait only for this plan.` 和随后的空格，两个版本各有 7/12 个计划通过组合检查。删句版有 3 条回复夹带另一计划的结果，原版为 0。每个场景每版只有两次，不能确认是删句导致差异。生产提示、派发策略、通知和 Todo 判断均未改动。

## 结果

| 观测项 | 原版 | 删句版 |
| --- | ---: | ---: |
| 两组执行者在时间上重叠的会话 | 3/6 | 3/6 |
| 所属计划的最终回调含预期结果 | 11/12 | 11/12 |
| 最终回调符合单独答复格式 | 10/12 | 10/12 |
| 执行者数量与执行轮次符合要求 | 10/12 | 10/12 |
| 同一计划的结果出现在多条本计划回复中 | 3/12 | 2/12 |
| 包含另一计划结果的回复条数 | 0 | 3 |
| 通过组合检查的计划 | 7/12 | 7/12 |
| 协调者调用 task_list 或 task_result | 15 | 17 |
| 模型调用总数 | 100 | 98 |
| 总 Token，含缓存输入 | 530801 | 537680 |

12 个会话均正常结束，全部模型调用有用量记录，临时工作区的文件清单与哈希未变。两条请求都在第一次派发回合结束前入队。只有 6 个会话出现执行者实际重叠，故保留全部样本，单列重叠情况。查询次数包含必要的结果读取，不能直接视为无效轮询。

[评测脚本](../scripts/plan_overlap.py)按初始运行 ID 匹配任务组与完成回调。每组分别检查首次回复和全部回调。组合检查要求最后一次回调已标记可交付、内容精确匹配、同组仅一条回复含预期结果、没有另一组的结果、只有一位执行者且执行轮次符合要求、任务已投递。严格匹配允许标签后有空白，缺失文件可写绝对路径。结果标记只用于这批合成数据，不能证明每次读取都正确，也不能捕获所有自然语言串题。规则在首轮发现重复回复后补齐，12 轮均按同一版本离线重算。没有单独验证 Todo 跨计划写入、依赖阻塞、崩溃恢复或长期任务。

## 最值得修复的行为

- **续做容易跨计划。** `plan-follow-short-x5viwcbu` 中，协调者在 B 的派发回合尝试续做 A。A 的续做最终作为新任务记在 B 名下。A 的回调提到了 B 的结果，B 的回调又同时给出两个答案。另一次删句复测也在 A 的进度里带上了 B 的答案。
- **报告等待期间的重复提交消耗额度。** `plan-follow-base-cd5dcge4` 中，A 的通知待处理，连续 3 次续做提交被拒，随后创建新执行者，B 因普通调用预算耗尽而未能派发。两版合计 4 次续做场景只有 1/8 个计划通过组合检查。
- **派发和完成回调可能重复交付。** `plan-chain-base-_33m6esy` 中，协调者查询列表和结果共 7 次。两个派发回合已给出答案，两个完成回调再次给出相同答案。只看回调会漏掉这类重复。

缺失文件场景两版合计 8/8 个计划通过，但执行者可以把报告文件缺失视为任务完成，不能据此推断调度器的 blocked 状态已覆盖。

## 续做复测

2026-12-14，另跑 6 个 follow 会话，保留按计划等待的模式提示。原版沿用首轮二进制。中间版（`056433b8094d`）调整 [task_submit 说明](../../tools/task/tool_background.go)，区分读取报告和收到完成通知，同时移除运行中拒绝消息的查列表建议。当前版（`083f8e650c60`）让[等待通知的拒绝消息](../../runtime/internal/background/admission.go)也复用同一条指引。结束本轮前可完成独立工作，等待该任务的通知期间避免轮询、重试和新建替代任务。

| 版本 | 目录后缀（均以 plan-follow- 开头） | B 派发时尝试续做 A | 组合通过 | 模型调用 | 两组执行重叠 |
| --- | --- | ---: | --- | ---: | --- |
| 原版 | vs_d8gxz | 3 | A | 20 | 否 |
| 中间版 | 5r3g0umv | 0 | A、B | 14 | 是 |
| 中间版 | r759loao | 3 | 无 | 21 | 否 |
| 原版 | oa2_7jiv | 0 | B | 14 | 是 |
| 当前版 | 5a5op12l | 1 | A | 18 | 否 |
| 当前版 | k6mxlduz | 0 | A、B | 14 | 否 |

[回放统计](../scripts/review_batch.py)在 `dispatch_resumes` 中按派发请求和目标任务汇总不同调用，按原任务组标记归属，排除完成回调。未知归属留空。计数表示尝试，不能用于判定违规或成功。逐条核对原始工具返回后确认，这 7 次均因通知待处理被拒。首轮的 x5viwcbu 也有 3 次同类拒绝，随后才发生省略 ID 的新派发。[回归测试](../../runtime/internal/background/todo_activity_test.go)覆盖改写提示、换计划再次提交、通知领取后继续原任务。

当前版 3/4 个计划通过，5a5op12l 的 B 在派发和回调各答了一次。两个会话均无执行者实际重叠。各版只有一次遇到待处理拒绝，无法据此判断改善幅度。六次会话均正常结束，文件哈希未变，用量完整。前四次按表中顺序串行，后两次另行串行，与前批部分并行。

## 提前答复复测

**保留生产提示和完成回调。** 回放前 18 个会话的 36 个计划，8 个计划重复给出本组结果，全部在派发回复里已包含答案。新增两种提示变体，各版分别跑 2 次 chain、2 次 follow，共 12 个会话。三个版本使用相同模型和预算，组合检查规则保持不变。每一版的 8 个计划来自 4 个会话，不能当成 8 次独立实验。

| 版本 | 组合通过 | 派发提前给出结果 | 同组重复答复 | 夹带他组结果的回复 | 派发查询 | 执行重叠会话 | 模型调用 | 总 Token |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 现版 | 8/8 | 0 | 0 | 0 | 2 | 3/4 | 63 | 308972 |
| 改模式提示 | 6/8 | 1 | 1 | 0 | 17 | 1/4 | 72 | 398615 |
| 改派发回执 | 4/8 | 2 | 2 | 3 | 5 | 2/4 | 66 | 321181 |

[通用回放](../scripts/review_batch.py)在识别请求与运行 ID 时同步保存派发回复。[双计划回放](../scripts/plan_overlap.py)无需再次遍历全部帧。用 `dispatch_marker` 标记提前答复，用 `answer_frames > 1` 标记重复。一个计划可同时命中两项。另有[只在回调间重复的测试](../tests/test_plan_overlap.py)。旧 18 个会话逐字段核对，原有分数不变。

全部 30 个会话共 11 个同组重复答复的计划。按派发回合的工具调用 ID 追溯，10 个计划的 task_result 返回中已有目标编号，另 1 个出现在 task_list 返回中（`plan-chain-base-_33m6esy` 的 A）。派发查询计入两种工具，不含回调。仅限制 task_result 无法覆盖后者。查询也可用于找回旧任务或诊断阻塞，不能一概禁止。没有证据支持丢弃回调、维护已答文本缓存或新增交付状态。

现版与模式变体两批并行，按相反次序交替，回执变体随后两批并行。12 个会话均正常结束，用量完整，文件哈希不变。不同批次的负载和实际重叠有差异，现版在上次续做复测仍有重复答复，不能认定问题已解决。以下目录以 `plan-场景-后缀` 命名，均保留 audit.json 和原始协议。

| 版本与二进制 SHA-256 前缀 | chain 后缀 | follow 后缀 |
| --- | --- | --- |
| 现版 `083f8e650c60` | qs5a9vqi、dxtjauog | z1nchjhu、qhhq_elp |
| 改模式提示 `a6706d4aa47d` | wdsqhj7c、9cd64zqm | gxwkcgjw、ttjnoze5 |
| 改派发回执 `1a6105c5b2f3` | zgk_mpze、1sgpw2et | x6zli12n、aieklj5f |

两个变体分别用 Go overlay 单独构建。模式版保留 `Keep overlapping requests separate.`，将同一行后续文字换为 `After dispatch, report progress only. Wait for each plan's completion notice before reading its new results, resuming work or delivering its answer.`。回执版只将 backgroundAcceptance 中的 `Batch review.` 换为 `Batch review is automatic. After independent submissions, end this turn with progress only. Do not poll.`。

## 列表预览复测

**保留待领取结果预览。** 试验版只在 `completed`、`delivery=pending` 且有 `result_ref` 时省略任务和最近一次执行的两处结果正文。将之前 30 个会话中保存的 29 页列表重新交给试验版工具，省去 4 段正文，输出从 18246 降至 16957 字节。其余字段一致。`plan-chain-base-_33m6esy` 中带出编号的列表从 1615 降至 1067 字节。

两批并行，各批交替运行两个版本，每版含两次 chain 和两次 follow。模型和预算沿用首轮设置。8 个会话均正常结束，文件哈希未变，用量完整。按 `plan-场景-后缀` 查找本地记录。

| 版本与二进制 SHA-256 前缀 | chain 后缀 | follow 后缀 | 组合通过 | 重复答复 | 模型调用 | 总 Token |
| --- | --- | --- | ---: | ---: | ---: | ---: |
| 原版 `083f8e650c60` | 38ogrdik、5c1go6ox | o8_5khlz、21bn5xnn | 6/8 | 0 | 64 | 305687 |
| 隐藏预览 `c0cac585e8d0` | uybj22nd、wrr4fort | x01c66fz、spnfwbxw | 6/8 | 0 | 75 | 435246 |

每版有 3/4 个会话出现执行重叠。原版 o8_5khlz 有一条回复夹带另一计划结果。试验版只有 spnfwbxw 命中省略正文的条件，随后模型调用 task_result，尝试续做同一 ID 共 10 次，均被通知待处理规则拒绝，最终耗尽工作预算。无法据此归因于预览变化，也没有观察到值得增加例外规则的交付收益。试验版已撤下。

最终改动仅将结果显示规则从[运行时适配器](../../runtime/standard/subagents.go)集中到[列表工具](../../tools/task/tool_task_list.go)。待执行时只保留历史执行的正文，其他情况先比较再截取。相同正文显示一次，前缀相同但后文不同的两份结果都保留预览。用临时测试覆盖 7 种状态、2 种执行前标记、各 4 种任务与执行正文，共 224 种组合，与旧规则一致。将 38 个会话中的 33 页已输出列表重新序列化，20587 字节逐页一致。此检查无法补回试验版已省略的正文。最终重构使用回放和[适配器到工具的测试](../../runtime/standard/subagents_test.go)验证，表中数据仅用于评估隐藏预览的方案。

## 连续续做复测

**未合入新的重试提示。** 检查 spnfwbxw 的调用顺序后发现，10 次拒绝分成连续 4 次和 6 次，中间有一次 task_result。最后一次改变了参数，执行回执中的错误摘要未变。原有 task_submit 纠错只处理无效参数，通知待领取属于调度状态。

试验版复用相邻失败检查。仅当调度器返回通知待领取错误且单次执行的错误摘要相同时，在第二次拒绝后提醒一次，要求完成独立工作并结束本轮。插入其他工具后重新计数。脚本测试能触发提示，也能继续派发其他任务。该机制没有阻止模型再次提交。

同一 follow 场景、模型和预算，两个版本各 3 个会话，目录前缀为 `plan-follow-`。两批交替运行，第二批首个会话未完成，之后补跑该批余下两次，保留全部样本。文件哈希未变，用量均有记录。

| 版本与二进制 SHA-256 前缀 | 目录后缀 | 组合通过 | 执行重叠会话 | 待领取拒绝 | 模型调用 | 总 Token |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 原版 `cfc2f95544cf` | jbiz81n_、rm1auiqg、4necffku | 5/6 | 2/3 | 0 | 48 | 247024 |
| 提示版 `539701c6aac9` | f6ylx52n、c_3c1nvv、k1ri0ms6 | 1/6 | 0/3 | 5 | 64 | 458568 |

只有 c_3c1nvv 满足相邻重复条件。两次拒绝后发生查询，随后又有一次拒绝。f6ylx52n 在两次拒绝之间更新 Todo，未触发提示，会话以 incomplete 结束。两个版本在触发前的执行路径已经不同，不能将通过率或用量差异归因于提示。没有观察到足以支持增加规则的收益。撤下试验后重新构建的 headless 二进制与原版 SHA-256 一致。

[回放](../scripts/review_batch.py)的 `dispatch_resumes` 增加 `longest_streak`，统计同一派发请求、同一运行中对同一任务的最长连续续做调用数。按调用 ID 去重，改写 prompt 不打断计数，其他协调者派发工具或换目标打断计数。工作者和回调不参与统计。此项不判断调用成功或失败，也不改变评分。共回放 44 个会话，9 组请求与任务有多次续做调用，其中 5 组有相邻重复。后续比较应固定首次拒绝前的调用轨迹，单独验证后续提交次数和独立任务交付。

## 重复续做后等待通知

[执行器](../../agent/tools.go)在本轮当前计划已接收被拒的 `resume_id`、当前计划就是本轮运行且宿主仍确认计划有待处理工作时，允许用进度答复结束当前派发。触发条件为相邻两个批次都只有一次 task_submit，且均收到调度器的通知待领取错误，执行回执错误摘要相同。调度器的错误包含任务 ID，改写提示不改变它。复用[相邻失败检查](../../agent/internal/toolpolicy/recovery.go)，不解析面向模型的错误文本。

进度答复走正常的停止检查。通知回调、目标执行、恢复轮次、可执行待办、待办同步失败、待处理策略提示或排队中的用户补充不会触发。混合批次不拆分，穿插其他调用后重新计数。结束本轮后，尚未提交且未登记到待办的工作需要在后续回调处理。运行时无法从未发出的调用推断用户还有多少项工作。

**历史拒绝分布。** 2026-12-14 检查本地 56 份 `plan-*/trace/protocol.jsonl`。排除带父调用或子任务 ID 的消息，在同一运行内按工具调用 ID 配对。17 个协调运行共收到 40 次通知待领取拒绝，对应的每条 assistant 消息只含一次工具调用。按运行内工具调用顺序，5 个运行中有 13 次拒绝紧跟同一 `resume_id` 的待领取拒绝。其余 27 次包括首次拒绝和中间穿插其他工具的重试。消息顺序不能证明宿主当时仍有本计划的待处理任务，也不能推算能省下多少模型调用。保留连续失败条件和实时归属检查。

**固定轨迹。** 在 [标准运行时测试](../../runtime/standard/background_test.go)的临时 Go overlay 中，用本地脚本模型提交一个只读任务，等待真实工作者完成，再用改写后的提示连续续做同一 ID，最多 10 次。若仍在前台则下一次请求返回进度。完成通知到达后答复一次。对照仅关闭提前结束分支。两版都只启动一次执行，最终通知状态均为 delivered。

| 路径 | 重复实验 | 每次续做被拒 | 每次协调模型调用（含回调） |
| --- | ---: | ---: | ---: |
| 关闭提前结束 | 3 | 10 | 13 |
| 启用提前结束 | 10 | 2 | 4 |

[保留的回归测试](../../agent/guidance_test.go)用固定调用序列验证前台在第 3 次模型调用后给出进度，也检查独立提交、不同任务、未派发、宿主已无待处理工作、通知回调、可执行待办和停止策略要求修正的情况。另两条固定序列覆盖连续两次续做外部任务，以及同批向两个计划派发后连续续做另一计划的任务。两者都应执行后续独立工作并在第 5 次模型调用返回正常答复。[错误分类测试](../../agent/internal/toolpolicy/submission_test.go)验证伪造文本、权限拒绝、成功和多次执行回执不会触发。可用以下命令复查。

```bash
go test -count=1 -run 'TestPendingResume|TestResumeAfterNextAttemptFinishesDuringNotification' ./agent ./agent/internal/toolpolicy ./runtime/internal/background
```

**真实模型对照。** 两批交替运行 follow，沿用原模型和预算。原版 `cfc2f95544cf`（s1po5585、142tw4dk）与新版 `a1c62b33ecaa`（qjfiyfwr、rpy936o7）各 4/4 个计划通过，执行重叠分别为 2/2 和 1/2 个会话。四个会话均未发生待领取拒绝，只验证正常续做。上表中的节省只适用于固定轨迹。

## 首轮样本与复现

A 分为沿回执链查末尾编号、收到首份报告后让同一人续做、链尾缺失三种情况。B 始终要求另一位只读执行者查独立编号。每轮独立临时目录和新会话，使用 `tencent-wecom-myself/tencent-flash`、Super Agent、交互策略 `deny`，每会话最多 24 次调用、260000 Token、110 秒。两批按相反顺序发起，批次间有并行运行，模型采样、缓存和服务负载均可能变化。二进制 SHA-256 前 12 位分别为 `85f8efa375b1` 和 `f53ded615c32`，均已核对嵌入的提示正文。

以下删句对照命令在当前源码上会同时包含续做复测的修改。复测当前版可直接构建 ./cmd/headless 并只运行 follow 场景。

下表为本地 `evals/runs/` 子目录，原始协议位于各目录的 `trace/protocol.jsonl`。初次采集使用临时驱动，旧的四需求统计固定按四组计数。下列结果使用双计划脚本从原始记录重算，保存为 `plan-audit.json`，并核对输入提示和工作区文件哈希。新脚本直接生成 `audit.json`。

| 场景 | 原版目录 | 通过计划 | 删句版目录 | 通过计划 |
| --- | --- | --- | --- | --- |
| 回执链 1 | `plan-chain-base-_33m6esy` | 无 | `plan-chain-short-4_x9rfj5` | A、B |
| 回执链 2 | `plan-chain-base-ezt4djyf` | A、B | `plan-chain-short-jqeh2eum` | B |
| 续做 1 | `plan-follow-base-91fogmxk` | A | `plan-follow-short-qubmshug` | 无 |
| 续做 2 | `plan-follow-base-cd5dcge4` | 无 | `plan-follow-short-x5viwcbu` | 无 |
| 链尾缺失 1 | `plan-blocked-base-2lhlnywo` | A、B | `plan-blocked-short-26g1hoxh` | A、B |
| 链尾缺失 2 | `plan-blocked-base-1rueveyc` | A、B | `plan-blocked-short-gwat9h2z` | A、B |

从仓库根目录构建。运行最后一段会使用真实模型额度。评测脚本的退出码检查执行完整性，逐项结果见 `audit.json` 中各计划的 `clean` 字段。

```bash
set -e
d=$(mktemp -d)
sed 's/Wait only for this plan\. //' agent/mode/super_agent.md > "$d/candidate.md"
printf '{"Replace":{"%s/mode/super_agent.md":"%s/candidate.md"}}' "$PWD" "$d" > "$d/overlay.json"
go build -o "$d/base" ./cmd/headless
go build -overlay="$d/overlay.json" -o "$d/short" ./cmd/headless
cd evals
for trial in base:chain short:chain short:follow base:follow base:blocked short:blocked \
             short:blocked base:blocked base:follow short:follow short:chain base:chain; do
    python3 -m scripts.plan_overlap --binary "$d/${trial%:*}" \
      --model tencent-wecom-myself/tencent-flash --scenario "${trial#*:}"
done
```

## 批量续做的计划归属

复查本地 48 个 `plan-*/trace/protocol.jsonl`。只取 `task` 和 `task-2` 初始派发，排除子任务和回调，以请求 UUID、运行 ID 和工具调用 ID 匹配调用与结果。138 次 task_submit 中，97 次成功，接收回执中的计划 ID 均与派发运行 ID 一致。38 次携带 resume_id 的调用全部返回错误。按同一会话中接收回执的任务 ID 查找原计划，25 次指向其他计划，13 次指向本计划。没有 fork_from 调用。

这批历史记录能证明存在跨计划尝试，没有覆盖同一批成功续做多个计划的情况。[回归测试](../../agent/guidance_test.go)单独构造了该情形和跨计划派生。改动只影响成功接收后的计划标记，未修改已拒绝的调用或按答复文本去重。仍需另外测量重复答复。

```sh
go test -count=10 -run '^Test(BatchResumeOnlyYieldsForAcceptedPlans|PendingResumeYield|FinishedWorkerDoesNotPermitUnfinishedChecklistToClose|BackgroundDispatchContinuesExplicitlyRestoredTodoPlan|BackgroundResumeUsesCanonicalDemandWithoutRetainedRuntimeHistory|ResumeAfterNextAttemptFinishesDuringNotification|CompletionCannotResumeAnotherDemandPlan)$' ./agent ./internal/app ./runtime/internal/background
```

## 派发阶段读取已完成报告

复查本地 48 个会话的 96 个计划。按原派发运行 ID 和工具调用 ID 匹配 `task_result` 请求与结果，排除子任务和通知。只统计参数仅有 `id` 且 ID 属于本计划的查询。重复答复沿用 `answer_frames > 1`。

| 派发阶段的查询 | 重复答复 | 未重复答复 |
| --- | ---: | ---: |
| 至少一次返回 completed | 12 | 3 |
| 只有其他状态 | 1 | 9 |
| 没有符合条件的查询 | 0 | 71 |

历史记录无法证明查询发生时的回执仍可被领取，也无法确定省去一次模型请求会怎样改变后续动作。上述 12 例不能计作已消除的重复答复。仅从列表获知答案的路径仍然存在。

[脚本模型测试](../../agent/guidance_test.go)固定一次派发和一次读取，原逻辑第 3 次请求直接答复。新版在第 2 次请求后保留报告并走正常停止检查。[本地集成测试](../../runtime/standard/background_test.go)让 A 继续运行，B 在初次派发期间完成并被读取。B 的派发回复仅包含进度，随后 B、A 各进入一次自动验收。模型由本地测试服务提供，未重新运行在线模型。

```sh
go test -count=10 -run '^Test(DispatchReadLeavesFinalAnswerToReview|PendingResumeYield|PendingReviewRequiresOwnCompleteUnclaimedReport|DispatchReadsCompletedReportBeforeReview|CoordinatorReadsFullResultAndSharesPinnedInputWithWorker)$' ./agent ./runtime/internal/background ./runtime/standard
```

## 读取后交付的真实模型对照

2026-12-14，在跨计划清单修复之前，同一份源码构建两版 headless。基线用 Go overlay 将 [canYieldToBackground](../../agent/tools.go) 中的 `id := toolpolicy.LatestTaskRead(calls, results)` 替换为 `id := ""`，保留重复续做被拒后的等待路径。使用 `tencent-wecom-myself/tencent-flash`，每会话最多 24 次模型调用、260000 Token 和 110 秒。两批各两条并行队列，每条队列串行执行两版。每版各两个 chain 和两个 follow。目录前缀为 `plan-场景-`。

| 版本与二进制 SHA-256 前缀 | chain 后缀 | follow 后缀 | 组合通过 | 最终回调精确匹配 | 重复答复 | 模型调用 | 总 Token（含缓存） |
| --- | --- | --- | ---: | ---: | ---: | ---: | ---: |
| 关闭读取后等待 `5bd43314dc63` | j1q9ozwa、zse2uscm | ur3bhjq_、9gcf52xj | 6/8 | 6/8 | 0/8 | 68 | 364904 |
| 启用读取后等待 `99fb7b9ef017` | 2dnwrcol、zj4lz3hd | 4hfo2eu7、to9vdj3f | 4/8 | 5/8 | 0/8 | 75 | 488385 |

每版有两个会话的执行者发生重叠。八个工作区的文件哈希均未变化，用量记录完整。七个会话以 settled 结束，to9vdj3f 达到调用上限，仍计入分母。两版各有一个计划提前给出目标编号，但随后没有重复给出该编号。两版各有一个计划在派发中按 ID 读到本组 completed 报告。启用版没有出现自动等待进度回复，无法从这批样本判断该分支对成本或质量的影响。

- 2dnwrcol 的两个初始任务都显式选择了 snapshot。临时工作区没有 Git 仓库，两个任务都在创建工作区时失败。改派后 B 给出了正确答案，但两组都多用了执行者。
- 9gcf52xj 的 A 多次读任务、重新派发并尝试续做，B 没有获得独立执行者。两组未按要求完成。
- to9vdj3f 的 B 派发自己的任务后，直接用 A 的 plan_id 连续三次成功改写 A 的清单。B 读取本组结果时仍有未完成步骤，最后耗尽调用预算，没有完成回调。

[Agent 的后续修复](../../agent/agent.go)沿用已接收的派发标记和现有计划活动查询。当本轮已经派发自己的计划，直接修改另一份仍在执行或等待评审的清单会在保存前被拒绝。单独传 plan_id 显式重开、修改空闲计划和派发前恢复旧计划仍可用。这个限制仅防止隐式切换，不能推断用户意图。上表未测试修复后的真实模型表现。

```sh
go test -count=10 -run '^Test(DispatchCannotPatchAnotherPendingPlanImplicitly|DispatchReadLeavesFinalAnswerToReview|PendingResumeYield|BatchResumeOnlyYieldsForAcceptedPlans|OverlappingNotificationsUpdateOnlyTheirOwnStep|NotificationSyncWaitIsScopedToPlan|CompletionCannotResumeAnotherDemandPlan)$' ./agent
```

## 切换清单后仍按原请求核对派发记录

2026-12-16 的本地回归包含三个场景。B 派发后显式选中 C，或通过续做任务切到 C，再直接提交对忙碌计划 A 的修改。旧实现两种情况下都写入 A 一次。修复后均拒绝写入，活动清单仍为 C，省略计划 ID 后可以正常更新 C。先单独选中 A 仍可操作 A。

另一个脚本模型用例让本轮派发同组的另一个任务，随后读取可领取的历史报告。旧实现第 2 次调用后就结束派发，只显示等待通知。修复后保留第 3 次调用给模型回答。本轮派发并读取同一任务的对照仍在第 2 次调用后交给自动评审。这些用例只验证调用顺序和归属，未测在线模型表现。

```sh
go test -exec="sh $PWD/scripts/test-home.sh" -run '^Test(DispatchCannotPatchAnotherPendingPlanImplicitly|DispatchReadLeavesFinalAnswerToReview|PendingResumeYield|BatchResumeOnlyYieldsForAcceptedPlans|DispatchReadsCompletedReportBeforeReview)$' ./agent ./runtime/standard
```
