# PMC V4 · 单轮试用版

先在熟悉项目的 Codex 原会话里试一次。直接把解压后的 [SKILL.md](skills/pmc-owner/SKILL.md) 拖进对话，或让它读取这个文件的实际路径。只用 Skill 无需安装 Node，也不用找会话 ID。

> 读取附上的 SKILL.md，按它继续负责当前项目。自己选眼下最影响交付的一件事，有等待就换一件。交付能直接使用的结果，附证据位置，告诉我是否需要我处理。

这版可以在原会话里完成一次委托。V4 尚未接入飞书、独立 Web 页面或自动回执，结束后不会自行回来。第一次试用看它能否省掉一次追问。V3 台账按需使用，无需迁移数据或部署服务。

## 可选的命令行入口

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
