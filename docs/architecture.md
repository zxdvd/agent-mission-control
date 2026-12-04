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

图中 API、观察器、飞书接入和调度器都运行在同一个 `pmc-server` 进程中。网页 Manager 和已配对飞书私聊的普通问答由同一对话模块调用模型；受理执行委托后才走调度器。外部使用者通过 HTTP 访问工作区，SQLite 文件由服务进程锁定。前端构建由 Go 按需提供，单独使用 CLI 时无需 Node。[进程装配](../cmd/pmc-server/main.go) · [路由](../cmd/pmc-server/router.go) · [Web 托管](../cmd/pmc-server/web.go)

| 要改变的行为 | 先看哪里 | 谁持有对应状态 |
| --- | --- | --- |
| 外部 Agent 登记产物、关联事项、录入验证；展示代码交付列表 | [ledger](../internal/ledger) | 业务账本保存 Work、Artifact、两者的关系和 Verification，并根据已记录的事实计算交付视图。 |
| 安排跨项目计划、提出问题、记录决定 | [mission](../internal/mission) | 这里保存长期 Mission、分期 Plan、Attention 和 Update。计划到期时仍可查到持续负责的对象。 |
| 核对“是什么时候、从哪里看到的” | [observer](../internal/observer) | 外部系统持有 MR / CR 的事实；观察器负责只读发现、按项观察及同步进度，通过账本更新快照。 |
| 排队、按目标领取、续跑或核对中断的执行 | [execution](../internal/execution) | PMC 保存 Schedule、Pending、Run、尝试和交接。Herdr Core 报告进程状况，原生工具提供会话身份。 |
| 从 Web Manager 问答、改项目或委托工作 | [managerchat](../internal/managerchat) · [managerops](../internal/managerops) | 对话模块保存消息、引用与回执，操作目录描述可调用的工作区操作。浏览器执行导航、复制等本地动作。 |
| 与已配对飞书私聊对话、从群聊派活，或回复工作台摘要 | [feishu](../internal/feishu) | 接入模块保存配对关系、入站去重、摘要条目和回复状态。私聊入站消息关联到 Manager 对话轮次，群聊直接委托关联到相应执行。引用摘要的回复按条目指向原对话、问题或业务对象。[配对与摘要用法](feishu-manager.md) |
| 数据库升级、备份、总览和活动流 | [platform](../internal/platform) · [localconfig](../internal/localconfig) | 平台层管理数据库和跨领域读取。用户在设置页保存的集成配置另存于数据库旁的文件。 |

总览的「当前工作」由服务端在同一次 SQLite 读取中分组、排序和分页。待本人回答或核对的工作排在前面，其次是已开工的工作，最后是已有执行安排或有效计划承诺的工作。普通开放卡可在「全部工作」查看。原卡 Worker 的有效 `work_followup=none` 回执会将空闲卡单列在「无需后续」，业务状态仍为开放。有新的决定、明确交接或失败的验收时，按当前事实重新归类。只有上轮结束或结果正文的旧卡保留原分类。原卡上的「开始工作」记录一次手动开工，离开开放状态时结束；同步、补记和关联产物均不产生开工记录。[总览查询](../internal/platform/desk.go) · [跨页回归](../internal/ledger/current_desk_test.go)

## 一条外部 MR 怎样进入工作台

1. 开发者在 PMC 外创建 MR，用 `pmc artifact add URL` 登记。服务给产物分配身份；即使尚未建立 Work、也未配置 SCM，稍后仍可按 ID 找回它。[登记与身份归并](../internal/ledger/artifact.go)
2. 为它关联一项 Work 并指定关系。只有 `produces` 计入该工作的产出。若希望 PMC 自动跟进这项产物，设为 `managed` 并指定一个主要跟进对象。同一 MR 可同时作为另一项工作的参考。[产出计数测试](../internal/ledger/ledger_test.go)
3. 配置观察后，来源列表可以先证实 MR 仍开放或已合并；按项读取再补入修订、评审和合并资格等事实。若扫描中断，界面可以展示已知产物，同时说明该范围的总数仍待核对。[发现事实](../internal/ledger/discovery_evidence.go) · [覆盖状态测试](../internal/observer/coverage_test.go)
4. Worker 针对某次修订记录验证。随后 MR 新增提交，旧评审仍能打开，其适用性按新版本重新计算。若本次工作由 PMC 派发，Worker 还应写 Checkpoint 交还未处理输入；手工操作则可直接把下一步保存在 Work 上。[证据适用性](../internal/ledger/verification.go) · [执行交接](../internal/execution/checkpoint.go)

## 部署与恢复边界

### 项目主动跟进的权限

项目委托由目标、可读取的材料、可改变的对象和结果去向共同界定。执行者需要核对操作的实际影响，包括下游自动化和信息接收方。可在已有范围内完成的部分继续推进。新增影响需要用户决定时，先把已有成果和待决定的具体动作写回 PMC。比如读取指标、变更线上配置、把调查结论交给第三方，分别涉及不同的授权。[共同约定](../skills/pmc/SKILL.md#proactive-project-follow-up)

项目的“自动准备工作草稿”模式由服务实现。它复用工作台判断执行与等待状态的查询，挑选仍缺下一步的工作。Manager 模型只收到这个项目和该条工作已保存的材料。服务负责把返回的草稿和下一步一同写回原工作。项目开关、手动模式和恢复保护控制后台运行。[主动起草决策](adr/0006-project-drafts.md)

常规派工仍使用宿主账号的原生 Full Access 权限，业务 Skill 约束执行者的行为。飞书回执和已配置摘要使用各自的投递路径。项目起草流程没有接入这些执行和投递入口。[原生权限](../README.md#automatic-execution-permissions) · [飞书投递](feishu-manager.md)

### 服务访问与恢复

- 浏览器和 CLI 共用 API。非回环监听要求配置服务 token。浏览器用 token 换取绑定来源的会话，CLI 使用 bearer 凭据。浏览器会话在正常服务重启后有效，从备份恢复的工作区则需要重新登录。[浏览器会话测试](../cmd/pmc-server/web_session_test.go) · [备份恢复测试](../cmd/pmc-server/web_session_backup_test.go)
- 业务数据库有版本化迁移。备份恢复后会暂缓自动派工，操作者先核对原来的执行和外部结果，再显式恢复调度。数据库旁保存的集成配置需单独恢复或重配。[备份与恢复步骤](../README.md#backup-and-restore)
- 启用自动执行时，项目工作目录决定新任务从哪里开始。命令实际能访问什么取决于服务主机账号和原生运行时的权限配置。当前默认启动策略和各版本实测见 [运行权限](../README.md#automatic-execution-permissions) 与 [运行时实测](runtime-checks.md)。
