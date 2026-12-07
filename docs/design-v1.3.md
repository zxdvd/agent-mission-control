# v1.3 原案与现行实现对照

依据是 2026-12-01 的《Personal Mission Control：完整产品与技术设计方案》v1.3（`personal-mission-control-design-v1.3.md`）。原件自标为设计提案。下文保留原章节号、附录 A 的决策编号及“建议”标记，以便持有原稿的人逐项查回。仓库的四位数 ADR 记录现行实现中的取舍。

## 产品最先要解决什么

原案 §1.4 把“找回遗漏交付”列为第一条用户旅程：人直接在外部 Agent 完成开发，几天后还能从 PMC 找到需要跟进的 MR / CR。另四条旅程是持续处理评审、一次发布覆盖多项成果、一次答复处理多个例外，以及按长期目标选择近期工作。它们解释了为何 Delivery 可以先于自动运行时交付，也解释了为何有些信息应停留在 Activity，另一些则必须进入待处理队列。[最早的实现范围](https://github.com/zxdvd/agent-mission-control/blob/3e4ddeeae19003dfec10ca610150bc0c7b78e084/README.md) · [当前架构示例](architecture.md)

## 十条原始约束如何核对

沿用原案 §15.1 的编号。下列入口分别指向实现、测试或角色约定；产品效果仍需要真实使用验证。

| 原始编号 | 改动时要回答的问题 | 当前依据 |
| --- | --- | --- |
| INV-01 持久责任 | 终端关闭后，另一位执行者能否找回同一项工作的结果和下一步？ | [外部工作交接](../internal/ledger/overview_test.go) |
| INV-02 事实优先 | 能否从交付数字追溯到来源、时间和范围，识别尚未知的部分？ | [SCM 覆盖 ADR](adr/0003-scm-coverage.md) |
| INV-03 不丢待办 | 重启、查看 Activity 或执行期间收到新意见后，未处理的输入去了哪里？ | [领取与结算](../internal/execution/worker.go) · [重启测试](../internal/execution/execution_test.go) |
| INV-04 基本派工协调 | 同一接续目标或会话有在途尝试时如何避免重复启动？该保证只覆盖 PMC 管理的执行。 | [队列与领取](../internal/execution/worker.go) · [独立委托的边界](../internal/execution/manager_independence_test.go) |
| INV-05 Checkpoint 是交接 | 能否区分原生进程结束、该轮输入结算和业务事项完成？ | [执行结算 ADR](adr/0004-run-settlement.md) |
| INV-06 版本化验证 | 换了 head、基线或检查范围后，能否保留旧记录并判断其适用性？ | [证据 ADR](adr/0002-artifact-evidence.md) |
| INV-07 运行时可选 | 关闭自动执行后，外部 Agent 能否照常登记交付，并看见尚待处理的安排？ | [服务端 ADR](adr/0001-server-owned-workspace.md) · [无运行时派工测试](../internal/execution/execution_test.go) |
| INV-08 例外管理 | 哪些情况确实需要人作答？同一次回复能否记录已答、撤回失效项、保留未答问题？ | [Manager 约定](../skills/pmc-manager/SKILL.md) · [决定批次测试](../internal/mission/mission_test.go) |
| INV-09 业务策略在 Skills | 谁定评审人、合并时机、发布顺序？业务方组织这些步骤，PMC 提供关系、验证和接续。 | [Worker 约定](../skills/pmc-worker/SKILL.md) · [部署证据测试](../internal/ledger/ledger_test.go) |
| INV-10 多端共享一份状态 | Web 请求和 CLI 命令是否经过同一服务并读回同一结果？ | [路由装配](../cmd/pmc-server/router.go) · [CLI / Server 冒烟](../scripts/smoke.sh) |

## 原案附录 A 的决策去向

| 原案编号 | 原案选择 | v3 中的落点或边界 |
| --- | --- | --- |
| ADR-01–06 | 长期责任独立于会话；独立产品；Go Server / CLI；SQLite WAL、CGO-free 驱动、Goose 向前迁移；HTTP 与 CLI / Skills；独立 Web 构建 | Server 持有本地库，CLI 经 HTTP 使用，Web 可单独开发和构建。[服务端 ADR](adr/0001-server-owned-workspace.md) · [迁移](../internal/platform/database.go) · [构建](../Makefile) |
| ADR-07–12 | Artifact 可独立登记；确定性发现和观察；区分 tracked / managed；业务状态、交付状态、发布及验证证据各有含义 | 发布可以是一项独立 Work，通过覆盖关系和验证关联多项产物，已有评审按版本与范围复用。[交付与验证 ADR](adr/0002-artifact-evidence.md) · [观察与覆盖 ADR](adr/0003-scm-coverage.md) |
| ADR-13–17 | 时间或外部变化触发接续；Checkpoint 自动归属；原生会话可复用或替换；优先试用 HC，DSH 可选 | 当前 Agent 使用本次尝试的机器上下文提交交接。原生终端、对话身份和业务记录各有来源。[结算 ADR](adr/0004-run-settlement.md) · [运行时探测](runtime-checks.md) |
| ADR-18–22 | 多 Manager 共享事实，各自持有会话；调度只协调可识别的冲突；短期子任务留给原生 Agent；配置并发；沿用已有 Workspace 工具 | 原案中的“无通用 Claim”指跨 Manager 的通用业务锁。调度器仍须原子领取具体输入。工作目录由主机提供，并发槽位以实际配置为准。[独立派工](../internal/execution/manager_independence.go) · [并发配置](../internal/execution/concurrency.go) · [项目目录](../internal/execution/project_cwd.go) |
| ADR-23–26 | 滚动规划、弱依赖、按真实成果判断完成、由用户决定外部合并范围；区分 Attention、Highlight 和 Activity | Plan 可以跨 Mission，关闭时间窗口仍保留长期责任。回答问题后另行记录执行结果。[计划和决定测试](../internal/mission/mission_test.go) · [Manager 约定](../skills/pmc-manager/SKILL.md) |
| ADR-27–29 | 原生 Chat 与飞书后置；通用 Memory 延后；先验证可见的使用价值 | Web 对话和已配对飞书后来分别落地。持久聊天记录用于恢复上下文。原案另列的跨项目 Memory 仍属产品范围问题。[对话 ADR](adr/0005-manager-conversation.md) · [飞书接入](feishu-manager.md) |
| ADR-30–34（原案建议） | 单一主要跟进目标、每次尝试固定执行上下文、按领取批次结算、按环境共享部署证据、先交付 Delivery | 可分别核对改绑后的输入身份、迟到的 Checkpoint、共享部署证据和起始提交。这五项在原稿中的地位是工程建议。[改绑测试](../internal/execution/rebind_test.go) · [交接实现](../internal/execution/checkpoint.go) · [部署证据测试](../internal/ledger/ledger_test.go) · [起始提交](https://github.com/zxdvd/agent-mission-control/commit/3e4ddeeae19003dfec10ca610150bc0c7b78e084) |

## 原案提议与实现的差异

- **CLI。** §14 将 Cobra 列入建议技术栈。当前 CLI 使用仓库自己的命令表与解析逻辑，新增命令沿用实际入口。[命令表](../internal/cli/command.go) · [参数解析](../internal/cli/cli.go)
- **运行时。** §8 和 §17 要求先实测 HC / DSH 的身份和恢复。后续已记录固定版本上的跨进程恢复，以及 DSH SDK 在替换宿主后的续用；跨轮后台作业存活仍待独立验证。[实测条件与结果](runtime-checks.md)
- **消息接入。** §10.4 将原生 Chat 和飞书列作后续能力。现行 Web Manager 已支持持久对话和按需委托；飞书支持已配对的私聊或群聊，还可以在选定群里引用摘要继续原对话。[Web Manager](adr/0005-manager-conversation.md) · [飞书用法](feishu-manager.md)
- **真实业务验收。** §16–17 要求用真实实例验证 SCM 可见范围、批量发布及观察结果，并在日常使用中建立效果基线。仓库内的回归测试和本机运行时探测各有覆盖范围，不能据此给这些业务指标填写实测值。[SCM 现场核对项](local-scm.md) · [运行时实测范围](runtime-checks.md)
