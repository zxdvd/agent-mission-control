# PMC v3 设计文档

PMC 要让人或下一个接手的 Agent 知道三件事：一项工作已经交付了什么，有哪些证据，现在该谁做什么。即使工作从另一个终端开始，也可以登记成果并留下下一步。

| 要查的问题 | 入口 |
| --- | --- |
| PMC 应为用户承接哪些工作，如何验收？ | [PMC 产品约束](product-constraints.md) |
| v1.3 原案定下了什么，哪些建议后来落地了？ | [原案对照：10 条不变量、34 项决策与待验证事项](design-v1.3.md) |
| 事项、产物、执行和交接各自表示什么？ | [领域词汇](../GLOSSARY.md) |
| 一条外部 MR 怎样出现在工作台？哪个组件负责哪段状态？ | [架构与数据流](architecture.md) |
| 修改代码时应保持哪些行为？用什么核对？ | [仓库开发约束](../AGENTS.md) |
| 为什么责任和执行分开？什么条件下可以报告零项待合并？ | [架构决策记录（ADR）](adr/README.md) |
| 怎样操作现有系统？ | [启动、CLI、备份与恢复](../README.md) · [本机 SCM](local-scm.md) · [飞书接入](feishu-manager.md) · [原生运行时实测边界](runtime-checks.md) |

## 早期方案能追溯到哪里

| 阶段 | 当时留下的记录 | 对今天的意义 |
| --- | --- | --- |
| 早期 Agent Mission Control 与 Agent Workbench | 默认分支记录了 Cloudflare Workers / D1 版 AMC。另一条 `workbench` 分支保留了本机工作台的实现与试用历史。[AMC 快照](https://github.com/zxdvd/agent-mission-control/blob/b679a75fd5c1c6805e9d46aa347dc40c2722e076/README.md) · [Workbench 快照](https://github.com/zxdvd/agent-mission-control/blob/16bdc9640b8efbd3b6338536d0874914e2d6a9d5/README.md) | 二者可供历史比较。PMC 的部署、数据和执行合同以 `v3` 为准。 |
| PMC v1.3 产品设计 | 2026-12-01 原案将外部 Agent 已有的交付作为首条用户旅程。程序负责稳定身份、事实和接续，业务 Skill 负责怎么评审和发布。起始提交已写明先做交付与 CLI。[原案对照](design-v1.3.md) · [初始 README](https://github.com/zxdvd/agent-mission-control/blob/3e4ddeeae19003dfec10ca610150bc0c7b78e084/README.md) | 关闭运行时仍能登记和接手工作。原稿 §15.1 和附录 A 可分别追溯工程约束和产品取舍。 |
| PMC v1.3.3 工作区预览 | Web 首次落库时的 README 标明预览版本。随该提交进入仓库的样式保留了单列工作流、优先呈现决定、宽屏利用方式的设计说明。[版本说明](https://github.com/zxdvd/agent-mission-control/blob/eb6b42132ccda706b5f1f5d34985259af7697dbd/README.md) · [当时的样式](https://github.com/zxdvd/agent-mission-control/blob/eb6b42132ccda706b5f1f5d34985259af7697dbd/web/src/styles.css) | 总览优先回答“从哪里接着做、什么需要我决定”。后续实现将已保存的下一步和证据放入总览。[交接入口变更](https://github.com/zxdvd/agent-mission-control/commit/3a78f43eaae022460842ede89c9c51d6d32cb889) |
| 后续实现 | Web Manager 开始保存对话、按需派工，随后接入已有工作区操作。[对话与委托](https://github.com/zxdvd/agent-mission-control/commit/6728345001a5772e6889fd1bd5474612c67b6f93) · [操作目录](https://github.com/zxdvd/agent-mission-control/commit/4feadbe77e5f44f1679cd55ff9878f7fc86ad101) | 这些行为属于后续演进。这里的 ADR 按当前实现回溯整理。 |

v1.3 已与方案原稿核对。v1.3.3 独立预览文件未取得，该行依据首次提交的 README 和样式。架构核对基线为 [v3 的 111908f](https://github.com/zxdvd/agent-mission-control/tree/111908f0046a9452825e9fb83a5b1d16151a83f5)。

## 文档怎样维护

新术语放进词汇表。改变状态归属、跨模块合同或恢复语义时，在相应 ADR 写下取舍、代价和可复核的依据。具体命令、凭据配置和版本实测继续维护在各自的操作文档。这里借鉴了短 ADR、统一领域用语，以及从状态归属和可观察行为审视架构的做法。[mattpocock 的领域建模](https://github.com/mattpocock/skills/blob/fe3b143d813e0d9f0b22531e4e4c5f239745d643/skills/engineering/domain-modeling/SKILL.md) · [pstack 的架构方法](https://github.com/backnotprop/pstack/blob/4b327b30c6506be11d75cecd7a8dcad12f6e7185/skills/architect/SKILL.md) · [pstack 的验证原则](https://github.com/backnotprop/pstack/blob/4b327b30c6506be11d75cecd7a8dcad12f6e7185/skills/principle-prove-it-works/SKILL.md)
