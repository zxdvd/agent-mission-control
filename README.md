# PMC v11 · 个人项目工作台

在一台常在线主机上跟进多个项目。浏览器、CLI 和原系统回执读写同一份 SQLite，适合个人在两台桌面之间切换。项目主会话和处理评审的原会话可以不同。工作台沿用已有的执行工具，无需独立模型账号。

## 从 v11 分支启动

使用 Node.js 24 和 npm。在主机上执行以下命令。

```sh
git clone --single-branch --branch v11 https://github.com/zxdvd/agent-mission-control.git
cd agent-mission-control
npm ci
npm run build
npm start
```

打开 [本机工作台](http://127.0.0.1:4317)。构建也会生成可单独复制的 `release/` 目录。接入已有会话、评审和第二台桌面见 [首次接入](START-HERE.md)。前台浏览器每 5 秒只查本机版本和时间边界。默认不安装 Codex 全局钩子。

**当前评审范围**　内置入口接收已绑定评审的新评论。新补丁、分项投票和作者是否已经看过仍需查原平台。Inbox 暂不主动递交作者评审。`resolved` 记录原执行者报告的处理结果，不能单独证明修改要求已在当前版本落实。

## 日常使用

- 打开主会话可以讨论项目。没有连接时只保存项目笔记。已连接时通过 Codex 提交到原线程，回复由原会话使用 CLI 写回。不会同步原线程的整段聊天。
- 新事项默认只登记。在详情点「交给项目会话」才会投递一般委托。实际接手写 `started`，获得约定结果再写 `result`。
- 允许持续改进时，在一般委托里勾选「在这件事里主动寻找下一个改进点」，写明何时停。原会话会收到本项目标、停止条件和对照要求。收益由执行者根据实际证据判断，PMC 不启动常驻模型循环。
- 概览里的「评审待接手」列出已经具备条件、仍没有接手依据的评论和验证步骤。点进去可区分未连接、记录早于连接、来源不匹配和缺接手回执。它们由项目会话核对，不会变成新的审批。
- 从 Inbox 处理需要本人选择的事。共用问题答一次，已绑定的同名项目会话可收取决定，分别回报接收。批次放行只记录决定，不操作发布系统。
- 「例行与观察」对照应到和实到。「回看变化」可看最近一天或一周。无流量、缺少环境记录、已入队未接手都要继续核对。

## 同一台主机上的 CLI

```sh
node pmc.mjs help
node pmc.mjs status
node pmc.mjs work add lc18 --project Atlas --owner Codex --goal test --env staging2 --title '研发周报增量查询'
node pmc.mjs work add perf --project Atlas --owner Codex --goal task --title '改善部署页加载速度' --explore-until '连续两轮有流量的对照都没有稳定提速时结束'
node pmc.mjs --json status --project Atlas
node pmc.mjs show lc18
node pmc.mjs note --project Atlas --text '今晚上线仍等决定'
```

`--db /绝对路径/pmc.sqlite` 优先于 `PMC_DB`，默认 `~/.pmc/pmc.sqlite`。服务和 CLI 须指向同一个文件，尤其是不同工作目录、脚本或服务管理器下。服务支持 `serve --port 4317`。只监听回环地址，使用本机或 SSH 端口转发。运行包静态资源全部在本地。

## 先在独立库核对格式

```sh
node pmc.mjs --db ./example.sqlite ingest events.example.json --passive
node pmc.mjs --db ./example.sqlite status
node pmc.mjs --db ./example.sqlite show runtime
node pmc.mjs --db ./example.sqlite show lc18 --at 2026-01-12T10:10:30Z
```

[样例](events.example.json) 含五件合成工作和一个发布批次。`lc18` 在指定时点已部署但还没实测。`runtime` 上线后没有流量，不能结束。`--at` 过滤当时可见的事件，项目与事项定义沿用当前值。样例不会随服务启动写入任何库。

## 事件接入

用现有回调或已有任务结束时的命令传入证据。PMC 不替你创建公司内的 Webhook、DSH 任务或生产发布。支持三种输入。

```sh
node pmc.mjs ingest changes.json
node pmc.mjs receive gitlab note.json --host gitlab.example.invalid
node pmc.mjs receive gerrit comment.json --host review.example.invalid
node pmc.mjs event '{"id":"run42","ref":"night","kind":"run","for":"plan42","result":"ok","at":"2026-12-30T06:12:08+08:00"}'
node pmc.mjs receive gerrit changes.jsonl --host review.example.invalid --passive
node review.mjs gitlab --work lc18 --host gitlab.example.invalid note.json | node pmc.mjs ingest - --passive
node review.mjs gerrit --work lc35 --host review.example.invalid cr35.jsonl | node pmc.mjs ingest - --passive
```

每个平台可共用一个入口。`receive` 实时接收一条原始事件，按实例、源项目和评审编号匹配已绑定的工作。带 `--passive` 时支持同平台多条评审的 JSON 数组或 JSON Lines，一次归入各自事项。未绑定或不属于新评论的条数记为 `skipped`。仅在已确认文件都属于同一实例、项目和评审编号时使用 `review.mjs --work`，混入其他评审会整批拒绝。`--host` 为整个输入指定同一实例代号，多个实例请分开传入或让程序从各自的 URL 识别。

如果有稳定的原始记录地址，可以用 `work add` 的 `--link` 指定。接入数据的单个事项和每条事件也可以各自带上 `evidenceUrl`。在详情里可直接打开对应评审、部署或实测报告。只填写不含凭证、临时签名和令牌的 HTTP 或 HTTPS 地址。已连接的评审会另行显示当前实例、项目和编号。

单条 `event` 需要先有对应事项，例中的计划也要已有 `plan42`。批量 `ingest` 可同时包含 `projects`、`work`、`batches`、`events`、`notes`。所有来源的事件编号都须稳定、全库唯一，建议加来源前缀。重复投递同一编号且内容一致只保留一次，冲突则整批回滚。`at` 是带时区的实际发生时间，迟到时另给 `seenAt` 记录当时何时可见。时间不得早于发生时间。

已绑定时，新增信号可触发检查。**初次整理、回放历史和原执行者在当前轮主动登记进展，加 `--passive`。** 网页导入和带 `revision` 的整库快照只恢复数据。原评论处理完毕时，最后一条 `resolved` 可以不用 `--passive`，让程序核对期间到达的实时信号。`dispatch ID` 是主动尝试派工，可能接续绑定生效时间以后的历史记录。已占用投递编号的请求不会自动重发。

| 来源 | 要记录的事实 |
| --- | --- |
| GitLab / Gerrit | 评审转换器只保留来源标识、评论编号、时间和简短提示。GitLab 接收新增的 MR 评论，Gerrit 接收 comment-added。没有可靠评论 ID 时只可近似去重。原会话去原系统看正文。 |
| CI 与测试环境 | `revision` 确认候选版本。`ci`、`stage`、`test` 都要匹配 `rev`，部署和实测还要匹配 `env`。结果传 `result: "ok"` 或 `result: "failed"`，失败附简短依据。旧格式缺省结果按通过处理，未知结果不要写成这三种事件。需要自动接续时还要填 `show ID --json` 返回的 `link.origin`。版本变化后重新验。 |
| 原定时与监控 | `scheduled` 带本轮最晚回执 `due`，`run.for` 指向它。若原端确有一次失败后的重试，`retryOf` 指向前次失败的 `run.id`，不能把另一次独立执行当成重试。`sample` 需要实际构建、环境、时段、请求量、采集完整性和结果。项目开启自动核查后，新失败或可信异常才会唤起一次只读核查。缺回执不能证明漏跑。原定时每次回报时应一并登记已经确定的下轮时间，未登记时只显示本轮覆盖。 |
| 共用决定 | `shared` 的 `parties` 使用接收方完整项目名。`question` 给出问题、时限 `until` 和不答时的 `fallback`。可加字符串数组 `options`，以及其中一个值作为 `recommended`。用户能改写建议，提交后才生效。`answer.for` 指向问题，`receipt.for` 指向本次决定，另填 `party`。 |
| 一次发布，多项跟进 | 由 CLI 把 `production` 工作和 `batches` 一起登记。各自实测通过后才出现整批取舍。原发布系统回传 `released.builds` 的真实清单。只有发布发生当时放行有效且构建一致，才向已绑定的原会话分别投递核查，业务结果必须各自取证。 |
| 原端停止 | `stop` 立即关闭相应的本地续派。对原定时用 `for` 指向具体 `scheduled.id` 可只跳过一轮。对 `test` 评审用 `scope` 填 `verification` 可只停验证。界面中如勾选通知，会把改口交给该事项已绑定的原会话。`stopped.for` 指向该停止请求，只有收到原端回报才算已停。已发出的指令不会被 PMC 强制终止，原定时仍要由原调度器处理。 |

**多条告警属于同一工单。** 只有原系统已确认关联时，才给异常的 `run` 或 `sample` 加 `"ticket":{"system":"oncall.example.invalid","id":"INC-42"}`。同一项目、同一处理会话、同一核查范围、同一工单只发起一次核查。相似的标题或相近的时间不能证明是同一故障。来自不同来源的采样和运行仍需独立验收。

**上线几天后才出现 503。** 验收还缺样本且已有外部来源时，负责该项的原会话用 `listening` 登记等待。之后原系统传来同一生产构建、采集完整且有请求的 `issue`，只给该项已绑定的原会话投递一次只读核查。放行时窗只约束发布时刻。已验完、失联、已叫停、原端仍在处理或中途换了接收方，都不凭这条记录自动发起调查。原会话自己记录样本继续使用 `--passive`。独立的长期监控仍由 `watch` 和项目自动核查开关管理。

**复验一轮线上异常。** 核查结论不会自动关闭异常。如果同一版本的异常原因已处理，由原端写 `recheck`。`for` 指向最近一次异常样本，带当前 `rev` 和处理依据 `note`。这只标记复验起点，仍要取得其后约定数量的不同完整时段和真实请求。换版本请用新版本的独立观察事项。

**长期没有回报。** 已接手但连续七天没有新进展，工作台会列入「待核对」，不会据此自动重派。CLI 仍保留接手事实，并以 `silentDays` 标记。明确登记了等待条件的工作按条件跟进。

**同一计划的不同夜晚。** 前一晚的失败已有原会话排查，次晚又缺回执时，「待核对」里会同时保留排查进度和最早缺回执的计划编号。迟到的成功记录只补对应轮次。没有新回执不会调用模型或自动补跑。

## 轮末检查

已有执行器能提供可信的线程和轮次编号时，在原有的结束回调中调用一次。以下为格式示例。将两个编号换成当前回调的值。先用 `--passive` 观察，需接续时去掉该参数。

```sh
printf '%s\n' '{"threadId":"00000000-0000-4000-8000-000000000002","turnId":"t42"}' | node pmc.mjs --json turn-end - --passive
```

也接收 Codex [notify](https://developers.openai.com/codex/config-advanced/#notifications) 的 `agent-turn-complete` 对象，只使用 `thread-id` 和 `turn-id`。建议原处理器只转这两个编号，不保留消息正文。不要用项目名、会话标题或 Stop 的 `session_id` 代替线程编号。PMC 不安装或修改全局钩子。

`checked` 为当前线程实际匹配的绑定数。`gaps` 里 `reply` 表示尚未回到项目的消息，`start` 表示待核对接手，`result` 表示已接手还缺结果。这里不把同线程的另一轮当作本项完成证据，缺回报时不会重做原任务。

验证步骤可能先于评论处理结束到达，CI 回报也可能晚于实际部署。PMC 在本机保留实时信号与当时连接的对应关系。补齐前置条件或收到轮末回调后，只接续同一委托、同一来源、同一原会话当前仍欠的那一步。已验完、已叫停、已换版本或换会话都不续派。这个对应关系不会随导出迁移。没有轮末入口时，只会在后续有效事件到达时复核，工作台能看到谁尚未接手。

## 会话与回调

先在同一账号下运行 `node pmc.mjs doctor`，或在连接窗口点「检查主机」。它只运行 `codex queue --help` 和 `codex app-server daemon version`，不会发消息、启动服务或创建工作库。若未确认本机服务，先核对客户端版本和运行账号。在试验过的 Linux 版本上，`codex app-server --listen unix://` 可以在前台提供该账号的本机服务。无需另开已有服务。主机离线或服务缺失时，可能出现消息已经入队、原会话却没有恢复的情况。先核对原队列，不要重新投递。

**让原项目会话一次接入多条评审。** 先用 `ingest - --passive` 登记事项和历史，保存下列结构为 `links.json`，换成已确认的原线程 UUID、原项目目录和实际评审来源。上线后核查项只填 `ref`、`session` 和可选 `cwd`，不填 `review`。本次连接不回放旧评论。

```json
{
  "project": "Atlas",
  "items": [
    {
      "ref": "lc18", "session": "00000000-0000-4000-8000-000000000002",
      "cwd": "/srv/projects/atlas",
      "review": {"source": "gitlab", "host": "gitlab.example.invalid", "project": "88", "number": "18"}
    },
    {
      "ref": "lc35", "session": "00000000-0000-4000-8000-000000000003",
      "review": {"source": "gerrit", "host": "review.example.invalid", "project": "platform/tools", "number": "35"}
    }
  ]
}
```

```sh
node pmc.mjs connect links.json --passive
node pmc.mjs connect links.json
node pmc.mjs status --project Atlas
```

预检的 `wouldAdd` 是可新增数量。正式写入的 `added` 只计新连接，`unchanged` 保留原起始时间。查看 `skipped` 对应的逐项原因，没冲突的照常接入。实际委托类型来自已登记事项。项目主会话请在界面单独选定。

桌面和 CLI 会先检查配置版本再一起替换文件。若写入进程刚好在替换时被强制终止，重新加载后仍反复提示版本冲突，可在主机确认没有写入者，再检查配置旁残留的 `.lock` 文件。

工作台把选择写在数据库旁的 `<库文件>.runners.json`。也可以为服务和所有接入脚本同时指定 `PMC_RUNNERS` 绝对路径，详见 [禁用状态的示例](runners.example.json)。如果指定了外部配置，界面修改也写入该文件。请将示例编号换成真实值，并只启用确认过的条目。起始时间填写实际委托生效时间。`investigateAfter` 控制项目会话从何时核查新增失败，删去该字段即关闭此能力。

- `projects` 绑定一个项目的主会话。`bindings` 为评审或上线后核查逐项指定原线程。GitLab 用项目数字 ID 和 MR 的 IID，Gerrit 用项目路径及 change number。实例名与 `--host` 统一，省略时转换器从事件 URL 取主机名。
- 主机上的 Codex 需支持 `codex queue --thread UUID --message TEXT --resume`。会话发现另用 [Codex App Server](https://developers.openai.com/codex/app-server/) 的 `thread/list`，只列该目录最近 25 条候选。本机测试版本为 0.172.0-alpha.2，不同版本以 `codex queue --help` 和 `codex app-server --help` 为准。可用 `PMC_CODEX_BIN` 指定程序绝对路径。DSH、OpenCode 可用通用 CLI 回报，尚无专有会话唤起器。
- 可由同机的现有转发器向 `http://127.0.0.1:4317/hooks/gitlab` 或 `/hooks/gerrit` POST 一条原始事件。也可以在路径尾部加 `/lc18` 这类固定事项编号。服务端设置 `PMC_HOOK_TOKEN`，请求带同值的 `X-Gitlab-Token` 或 `X-PMC-Token`。原事件没有可靠实例名时设置 `PMC_REVIEW_HOST`。默认不开启接收。
- 桌面上的「查看会话最近一轮」只查询当前绑定会话的最近一次状态和时间。部分 Codex 版本不支持该查询。其他工作也可能在同一会话进行，查询不会改变事项或触发新的执行。
- 队列返回成功只证明已入队。有警告、超时或异常中断会保留待核对记录。先查原会话，再按实情补录接手或结果。没有后台模型循环。只有事件进入、主动读取和已有调度的回报会推动判断，PMC 看不到未上报的工作。

## 备份与迁移

```sh
umask 077
node pmc.mjs export > pmc-export.json
node pmc.mjs --db ./recovered.sqlite ingest pmc-export.json --passive
node pmc.mjs --db ./recovered.sqlite status
```

导出含项目、工作、批次、笔记和原始回执。主机绑定单独保留。网页接入上限 4 MiB，更大的文件用 CLI。切换时先停掉旧的接入路径，再给新库绑定，避免两个运行实例对同一个事件源派工。

## 从源码构建

使用 Node.js 24 和 npm，运行 `npm ci`、`npm run build`、`npm start`。运行包位于 `release/`。`npm run verify` 执行类型检查、构建和测试。Linux 上用 `BROWSER_PATH=/usr/bin/chromium npm run verify:all` 还会在临时目录解压式运行，检查两个浏览器、项目主会话和六项目回看。验收用本机隔离替身，不向真实账号投递。关键选择见 [DECISIONS.md](DECISIONS.md)。

使用支持上述命令的 Codex Linux 客户端时，另可跑 `npm run verify:client`。它为真实 CLI 建临时工作目录和 HOME，用回环端口的固定响应代替模型，验证原线程上下文、队列、无服务警告和重投。不会验证公司 GitLab、模型判断或实际测试环境。
