# PMC V4 · 试用版

从一个有多件事要推进的项目开始。在熟悉该项目的原生 Agent 会话里加载 [pmc-owner](skills/pmc-owner/SKILL.md)，或让它直接读取该文件。说清目标和优先方向，就可以开始。

> 继续负责客户门户。这周先保证账单迁移能交付，影响客户使用的问题也别漏。你自己排，做出结果再告诉我。

负责人从已有资料找回旧决定，自行选活。某件事在等时，继续做其他事。在原讨论中交付结果，说明有没有需要你处理的事。你可以随时调整方向或接手。

单轮工作直接做完。需要跨轮时，给同一会话一个能判断何时完成的阶段目标。例如「本次做到迁移结果可评审，或只剩需要外部解决的阻塞」。V3 台账按需使用，无需迁移数据或部署新服务。

## 直接试用

在工作项目目录运行，用本机已有的 Codex 会话 UUID 替换示例中的变量。需要 Node.js 24 和 Codex CLI，无需安装依赖。

```sh
node /path/to/pmc-v4/pmc.ts "$SESSION_ID" '继续负责客户门户，优先处理影响账单迁移的事。做到可以评审或只剩外部阻塞。'
node /path/to/pmc-v4/pmc.ts "$SESSION_ID"
```

第一行随委托发送当前 Skill 正文，调用一次 `codex exec resume`。第二行只读最近一轮，运行中也可以查。回复写到标准输出，模型、状态、耗时和本轮 token 写到标准错误。用量来自本机 Codex 会话记录，缺失时显示未知。已用 Codex CLI 0.172.0-alpha.2 试过。当前入口不会在一轮结束后自行重启。

## 在原生会话中直接点名 Skill

Codex 和 DSH 都能从工作项目的 `.agents/skills/` 读取 Skill。在项目根目录执行一次，把下面的路径换成 V4 的实际位置。链接会随本地 V4 更新。

```sh
mkdir -p .agents/skills
ln -s /path/to/pmc-v4/skills/pmc-owner .agents/skills/
```

在 Codex 原会话里用 `$pmc-owner` 加上委托。DSH 里直接点名 `pmc-owner`。使用原生目标时让进程保持运行。DSH 0.2.2-rc.5 重启后会保留目标，但自动接续会停。查看 `/goal`，需要继续时用 `/goal resume`。手动恢复计入人工接力。

[如何判断能否长期交托](TRIAL.md)
