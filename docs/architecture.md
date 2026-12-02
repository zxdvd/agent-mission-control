# PMC v3 架构

PMC 将持续负责的工作、实际交付的产物、可核查的证据和下一步保存在同一个个人工作区。最小可用路径只有 `pmc-server`、SQLite 和一个 HTTP 客户端。观察 GitLab / Gerrit、启动 Agent、接收飞书消息都是可选能力。[起始设计](https://github.com/zxdvd/agent-mission-control/blob/3e4ddeeae19003dfec10ca610150bc0c7b78e084/README.md) · [领域词汇](../GLOSSARY.md)

v1.3 §3 将稳定身份、外部观察、输入持久化与调度去重交给程序，把“下一步做什么”交给执行者和业务 Skills。比如一批 MR 一起上线，发布方可以用一个 Work 关联多项产物，再按环境写入验证；选择流水线、发布顺序和回滚时机由发布方决定。[v1.3 原案与现行实现](design-v1.3.md)

## 进程与边界

```mermaid
flowchart TB
    web["浏览器 · React 工作区"] --> api["Go 服务 · /api/v1"]
    cli["人或外部 Agent · pmc CLI"] --> api
    api --> db[("SQLite · 工作区记录")]
    scm["GitLab / Gerrit"] -->|列表与详情事实| obs["SCM 观察器"]
    obs -->|观察与覆盖状态| db
    fs["已配对飞书会话"] <-->|消息、回执与可选摘要| bridge["飞书接入"]
    bridge <-->|待处理输入与回执| db
    db <-->|领取输入与结算| scheduler["执行调度器"]
    scheduler --> hc["Herdr Core · 终端进程"]
    hc --> native["Codex / DSH · 原生会话"]
    native -->|通过 pmc 读上下文、写交接| cli
```

图中 API、观察器、飞书接入和调度器都运行在同一个 `pmc-server` 进程中。Web Manager 的普通问答由服务内的对话模块调用模型；受理执行委托后才走调度器。外部使用者通过 HTTP 访问工作区，SQLite 文件由服务进程锁定。前端构建由 Go 按需提供，单独使用 CLI 时无需 Node。[进程装配](../cmd/pmc-server/main.go) · [路由](../cmd/pmc-server/router.go) · [Web 托管](../cmd/pmc-server/web.go)

| 要改变的行为 | 先看哪里 | 谁持有对应状态 |
| --- | --- | --- |
| 外部 Agent 登记产物、关联事项、录入验证；展示代码交付列表 | [ledger](../internal/ledger) | 业务账本保存 Work、Artifact、两者的关系和 Verification，并根据已记录的事实计算交付视图。 |
| 安排跨项目计划、提出问题、记录决定 | [mission](../internal/mission) | 这里保存长期 Mission、分期 Plan、Attention 和 Update。计划到期时仍可查到持续负责的对象。 |
| 核对“是什么时候、从哪里看到的” | [observer](../internal/observer) | 外部系统持有 MR / CR 的事实；观察器负责只读发现、按项观察及同步进度，通过账本更新快照。 |
| 排队、按目标领取、续跑或核对中断的执行 | [execution](../internal/execution) | PMC 保存 Schedule、Pending、Run、尝试和交接。Herdr Core 报告进程状况，原生工具提供会话身份。 |
| 从 Web Manager 问答、改项目或委托工作 | [managerchat](../internal/managerchat) · [managerops](../internal/managerops) | 对话模块保存消息、引用与回执，操作目录描述可调用的工作区操作。浏览器执行导航、复制等本地动作。 |
| 从已配对飞书会话派活，或回复个人群的工作台摘要 | [feishu](../internal/feishu) | 接入模块保存配对关系、入站去重、摘要条目和回复状态。直接委托关联到相应执行；引用摘要的回复按条目指向原对话、问题或业务对象。[配对与摘要用法](feishu-manager.md) |
| 数据库升级、备份、总览和活动流 | [platform](../internal/platform) · [localconfig](../internal/localconfig) | 平台层管理数据库和跨领域读取。用户在设置页保存的集成配置另存于数据库旁的文件。 |

## 一条外部 MR 怎样进入工作台

1. 开发者在 PMC 外创建 MR，用 `pmc artifact add URL` 登记。服务给产物分配身份；即使尚未建立 Work、也未配置 SCM，稍后仍可按 ID 找回它。[登记与身份归并](../internal/ledger/artifact.go)
2. 为它关联一项 Work 并指定关系。只有 `produces` 计入该工作的产出。若希望 PMC 自动跟进这项产物，设为 `managed` 并指定一个主要跟进对象。同一 MR 可同时作为另一项工作的参考。[产出计数测试](../internal/ledger/ledger_test.go)
3. 配置观察后，来源列表可以先证实 MR 仍开放或已合并；按项读取再补入修订、评审和合并资格等事实。若扫描中断，界面可以展示已知产物，同时说明该范围的总数仍待核对。[发现事实](../internal/ledger/discovery_evidence.go) · [覆盖状态测试](../internal/observer/coverage_test.go)
4. Worker 针对某次修订记录验证。随后 MR 新增提交，旧评审仍能打开，其适用性按新版本重新计算。若本次工作由 PMC 派发，Worker 还应写 Checkpoint 交还未处理输入；手工操作则可直接把下一步保存在 Work 上。[证据适用性](../internal/ledger/verification.go) · [执行交接](../internal/execution/checkpoint.go)

## 部署与恢复边界

### 项目主动跟进的权限

接手项目授权 Manager 跟进工作。它可以用已获准的只读接口核对线上日志、指标和发布记录，将结论写回 PMC，并在原委托范围内安排下一步。比如发布后错误率升高，Manager 可以核对异常开始时间与发布版本、准备修复或回滚方案。实际回滚、重启、改配置或写生产数据，须由用户明确指定动作和目标。能间接触发部署的合并、推送和流水线同样受此约束。[Manager 与 Worker 的共同约定](../skills/pmc/SKILL.md#proactive-project-follow-up)

飞书回执沿原消息返回，主动摘要仅沿用户已开启的提醒群发送。巡检若发现需要请同事协助，可以先在 PMC 写明收件人、原因和拟发内容，取得相应授权后再发送。群里出现项目名、已有配对或机器人有发送权限都不足以授权新联络；自动跟进也不能自行更换提醒群。[现有飞书投递路径](feishu-manager.md)

**执行边界。** 当前通用自动执行默认以宿主账号的原生 Full Access 权限运行，这些 Skill 规定的是行为。要为无人值守的项目接手提供技术保证，执行端需只给该项目的生产观测读权限，并把发信凭据和目的地选择留给受控投递端。子任务、重试和恢复后的执行应继承同一范围。验收用测试环境核对三个结果：能读指标并保存结论，生产写操作（含间接部署）被拒绝，发往未授权会话的消息无法入队或投递。[当前运行权限](../README.md#automatic-execution-permissions) · [原生权限实测](runtime-checks.md)

### 服务访问与恢复

- 浏览器和 CLI 共用 API。非回环监听要求配置服务 token。浏览器用 token 换取绑定来源的会话，CLI 使用 bearer 凭据。浏览器会话在正常服务重启后有效，从备份恢复的工作区则需要重新登录。[浏览器会话测试](../cmd/pmc-server/web_session_test.go) · [备份恢复测试](../cmd/pmc-server/web_session_backup_test.go)
- 业务数据库有版本化迁移。备份恢复后会暂缓自动派工，操作者先核对原来的执行和外部结果，再显式恢复调度。数据库旁保存的集成配置需单独恢复或重配。[备份与恢复步骤](../README.md#backup-and-restore)
- 启用自动执行时，项目工作目录决定新任务从哪里开始。命令实际能访问什么取决于服务主机账号和原生运行时的权限配置。当前默认启动策略和各版本实测见 [运行权限](../README.md#automatic-execution-permissions) 与 [运行时实测](runtime-checks.md)。
