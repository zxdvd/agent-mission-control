# 在 PMC v3 上开发

开始每个任务前必读 [PMC 产品约束](docs/product-constraints.md)。

本分支实现 Personal Mission Control。先按改动范围查 [架构与状态归属](docs/architecture.md)、[领域词汇](GLOSSARY.md) 和 [已有决策](docs/adr/README.md)。通过 PMC 操作实际工作时，使用仓库已有的 [PMC](skills/pmc/SKILL.md)、[Manager](skills/pmc-manager/SKILL.md) 或 [Worker](skills/pmc-worker/SKILL.md) 操作指引。

## 交付到 GitHub

PMC 的改动直接提交到 `v3`，不提 PR。完成本地提交后运行 `git fetch origin v3` 和 `git rebase origin/v3`，保留远端已有改动，验证后执行 `git push origin HEAD:v3`。如果远端已前进，重新 fetch、rebase 并验证，使用普通 push。

## Bug fixes

When fixing a defect, look for the same cause in other callers and fix any confirmed occurrences in the same change. Cover the shared behavior with a regression test where practical.

For duplicate UI actions, compare what each control opens or changes. Check page headers, toolbars, empty states and responsive layouts. Different captions can lead to the same form.

## 修改时要保持的行为

- **程序与业务 Skill 的分工。** 程序负责事实、身份、重试和待办的可靠性。评审人选择、发布顺序、是否升级给人等业务判断归执行者和业务 Skill。增加跨模块约束前，先查 v1.3 的既有不变量和原案中仍待验证的建议。[原案对照](docs/design-v1.3.md)
- **工作区 API。** Web 与 CLI 从同一服务读取业务状态。增加工作区路由时同步核对 Manager 操作目录和 CLI 命令；聊天传输、执行凭据专用的 checkpoint 等例外在路由覆盖测试中列出。[服务端覆盖测试](cmd/pmc-server/manager_operations_catalog_test.go) · [CLI 覆盖测试](internal/cli/manager_operations_test.go)
- **已有数据。** 新增迁移追加在服务启动时的迁移列表末尾，位置决定版本号。修改产物身份或跟进对象时保留旧 ID 引用、证据及已排队输入的身份。[迁移注册](cmd/pmc-server/main.go) · [身份归并测试](internal/ledger/ledger_test.go) · [改绑测试](internal/execution/rebind_test.go)
- **并发与重试。** 支持版本检查的写入携带刚读到的 revision。遇到冲突，重新读取目标后再决定变更。重试支持 request ID 的同一请求时复用原 ID 与载荷。决定批次遇到过期问题要整体回滚；返回逐项回执的批量更新要呈现部分成功，只重试仍需处理的项。[决定批次](internal/mission/mission_test.go) · [批量修改](internal/ledger/ledger_test.go)
- **交付证据。** 展示 SCM 结论时保留来源、范围和时间。“零项待合并”要读取对应范围的 `coverage.confirmed_zero`。使用验证记录时核对对象、head、适用的 base 和检查范围。[交付与证据](docs/adr/0002-artifact-evidence.md) · [覆盖语义](docs/adr/0003-scm-coverage.md)
- **执行边界。** 手工登记交付、记录下一步在关闭自动运行时仍须可用。改动调度、取消或重试时，分别保留进程状态、Checkpoint 和业务结果；原执行状态未知时先核对。合并外部变更须遵循用户在该范围的授权。[执行决策](docs/adr/0004-run-settlement.md) · [Worker 指引](skills/pmc-worker/SKILL.md)
- **Manager 入口。** 普通问答只记录对话。工作区操作沿用已有合同，受理委托后用保存的 Work / Run 回执报告进度。凭据交给专用设置表单处理。[Manager 决策](docs/adr/0005-manager-conversation.md)

## 怎样验证改动

后端和 CLI 的常规入口是 `make check`，其中包括测试、vet、两个 CGO-free 二进制和通过 HTTP 连接真实服务的 CLI 冒烟检查。浏览器行为使用 `make check-web`，需预先安装 Playwright Chromium。可先运行上面链接的相关包或场景。原生工具或公司实例的实际行为需核对对应环境，并在报告中写清使用的是 fixture、原生进程还是实际外部服务。[构建入口](Makefile) · [浏览器测试](web/tests) · [原生探测的验证范围](docs/runtime-checks.md)
