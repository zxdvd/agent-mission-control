# PMC v11 · 个人项目工作台

在一台常在线主机上跟进多个项目。浏览器、CLI 和原系统回执读写同一份 SQLite，适合个人在两台桌面之间切换。项目主会话和处理评审的原会话可以不同。工作台沿用已有的执行工具，无需独立模型账号。

先读 [产品约束](DECISIONS.md)。从空库开始，不做旧版兼容或数据迁移。仍有效的委托按当前目标接管。

## 从 v11 分支启动

使用 Node.js 24 和 npm。在主机上执行以下命令。

```sh
git clone --single-branch --branch v11 https://github.com/zxdvd/agent-mission-control.git
cd agent-mission-control
npm ci
npm run build
npm start
```

打开 [本机工作台](http://127.0.0.1:4317)。构建也会生成可单独复制的 `release/` 目录。接入已有会话、评审和第二台桌面见 [首次接入](START-HERE.md)。前台浏览器每 5 秒只查工作台版本和时间边界。默认不安装 Codex 全局钩子。

**打开「待我处理」。** 这里跨项目列出待我决定和待我评审的工作项。点项目名看进展，点整行进入与项目内相同的事项详情，在那里决定、评审或对话。返回后保留筛选和滚动位置。按 Ctrl / ⌘ + K 跨项目查找。J / K 选行，F 反馈，R 打开评审，Enter 看事项，Esc 返回。

对只读评审或已委托跟到实测的 MR 和 CR，原会话核对当前版本、讨论和处理依据后，把值得看的改动连同风险、建议和原链接递进 Inbox。你在原平台评审。同版凭据回报后，两台桌面都会撤下提醒。换版或出现新意见时先收回旧建议。PMC 依靠原会话或现有接入脚本读回平台状态，不会自行登录评审平台。

## 日常使用

- 项目和事项各有对话，从首页和项目进入同一事项，共用一份记录与草稿。对话上方标明收件人。评审反馈只发给已连接的原会话，未连接时只保存笔记。其他事项有原执行者就发给原执行者，未绑定的一般工作和决定追问交给本项目主会话。回复由原会话使用 CLI 写回，不会同步整段聊天。
- 提问使用 `note --project 项目 --reply-to 消息ID --text 回答` 直接答复。只有本人明确要求修改送审版、原会话已核实范围且允许跟到实测时，接手者才在该命令中加 `--rework`。成功后再动手，仍按本项记录新版、对应构建、CI、测试环境部署和实测。即使原平台提前回传了 `offer`，旧版和未通过实测的新版也不催评审。只读分析、停止验证或改派后不能借反馈扩大委托。
- 新事项默认只登记。在详情点「交给项目会话」才会投递一般委托。实际接手写 `started`，获得约定结果再写 `result`。
- 允许持续改进时，在一般委托里勾选「在这件事里主动寻找下一个改进点」，写明何时停。原会话会收到本项目标、停止条件和对照要求。只要全局 Inbox 还有已递交、待本人评审的改动，持续改进事项会带上 `pendingReviews` 数量。执行者优先收尾，暂缓新增可选改动。已交办工作、线上异常和补证照常。每次新增可选改动前以最新 `show` 为准。该提示约束执行者的工作选择，不会强制停止在途会话。
- 在「待我决定」的事项详情里可以直接点选，也能另写答案。共用问题答一次，已绑定的同名项目会话可收取决定，分别回报接收。批次放行只记录决定，不操作发布系统。点「处理记录」查本人决定、评审回执和反馈。
- 在 Codex 里用 `node pmc.mjs --json status` 跨项目看 Inbox。待你决定看 `stats.ask`，待你评审看 `stats.authorReviews` 和各项的 `review.offer`。实测已完成的改动也可能仍值得你看。
- 从「长期委托」跨项目查看例行任务、条件触发和持续改进。点一行回到原事项看回执、产出或对话。项目里的「例行与观察」也能进入同一份清单。「跟进缺口」保留缺回报或尚未接手的事项，由执行者和项目会话核查。

## 同一台主机上的 CLI

```sh
node pmc.mjs help
node pmc.mjs status
node pmc.mjs work add lc18 --project Atlas --owner Codex --goal test --env staging2 --title '研发周报增量查询'
node pmc.mjs work add perf --project Atlas --owner Codex --goal task --title '改善部署页加载速度' --explore-until '连续两轮有流量的对照都没有稳定提速时结束'
node pmc.mjs --json status --project Atlas
node pmc.mjs routines --project Atlas
node pmc.mjs show lc18
node pmc.mjs note --project Atlas --text '今晚上线仍等决定'
```

`--db /绝对路径/pmc.sqlite` 优先于 `PMC_DB`，默认 `~/.pmc/pmc.sqlite`。服务和 CLI 须指向同一个文件，尤其是不同工作目录、脚本或服务管理器下。服务支持 `serve --port 4317`。运行包静态资源全部在本地。

默认仅监听本机。两台桌面直连时，设置 `PMC_HOST` 为主机的内网 IP，设置 `PMC_WEB_TOKEN` 为固定工作台令牌。`serve --host IP` 优先于 `PMC_HOST`。内网监听缺少令牌会拒绝启动。启用后每个浏览器登录一次，有效期一年，脚本可用 `Authorization: Bearer <令牌>` 访问工作台 API。评审回调单独使用 `PMC_HOOK_TOKEN`。HTTP 不加密，只在可信内网使用。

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

每个平台可共用一个入口。`receive` 实时接收一条原始事件，按实例、源项目和评审编号匹配已绑定的工作。带 `--passive` 时支持同平台多条评审的 JSON 数组或 JSON Lines，一次归入各自事项。未绑定或不在接入范围的条数记为 `skipped`。`review.mjs --work` 只做单条评审的历史评论转换，混入其他评审会整批拒绝。`--host` 为整个输入指定同一实例代号，多个实例请分开传入或让程序从各自的 URL 识别。

如果有稳定的原始记录地址，可以用 `work add` 的 `--link` 指定。接入数据的单个事项和每条事件也可以各自带上 `evidenceUrl`。在详情里可直接打开对应评审、部署或实测报告。只填写不含凭证、临时签名和令牌的 HTTP 或 HTTPS 地址。已连接的评审会另行显示当前实例、项目和编号。导入的评审快照和验证记录若指向不同来源，先保留在项目的「跟进缺口」。确认连接后只采信该来源的记录。历史回看不会套用今天的绑定。

单条 `event` 需要先有对应事项，例中的计划也要已有 `plan42`。批量 `ingest` 可同时包含 `projects`、`work`、`batches`、`events`、`notes`。所有来源的事件编号都须稳定、全库唯一，建议加来源前缀。重复投递同一编号且内容一致只保留一次，冲突则整批回滚。`at` 是带时区的实际发生时间，迟到时另给 `seenAt` 记录当时何时可见。时间不得早于发生时间。

已绑定时，新增信号可触发检查。**初次整理、回放历史和原执行者在当前轮主动登记进展，加 `--passive`。** 网页导入和带 `revision` 的整库快照只恢复数据。原评论处理完毕时，最后一条 `resolved` 可以不用 `--passive`，让程序核对期间到达的实时信号。`dispatch ID` 是主动尝试派工，可能接续绑定生效时间以后的历史记录。已占用投递编号的请求不会自动重发。

| 来源 | 要记录的事实 |
| --- | --- |
| GitLab / Gerrit | 新评论交回原会话看正文。无可靠评论 ID 时只能近似去重。对已连接的 `analysis` 和 `test` 委托，`receive` 和 HTTP 回调还识别 GitLab MR 创建和提交变更、Gerrit 新补丁集及结构化的分项负票。单独的 `Code-Review -1` 不唤醒会话，附有正文的评论照常接收。换版或分项变化会撤回过时建议。只读评审只自动交回新评论，其他状态由原端读回。 |
| CI 与测试环境 | `revision` 确认候选版本。`ci`、`stage`、`test` 都要匹配 `rev`，只有部署和实测需要填写 `env`。每一步必须明确写 `result: "ok"` 或 `result: "failed"`，失败附简短依据。缺失结果或含未声明的字段会拒绝写入。没有真实结果时继续等。需要自动接续时还要填 `show ID --json` 返回的 `link.origin`。版本变化后重新验。 |
| 原定时与监控 | `scheduled` 填约定启动时间 `startAt`、最晚回执时间 `due` 中已知的一项或两项。实际接手写 `started`，结束写 `run`，两条的 `for` 都填该轮 `scheduled.id`。原端确有一次失败后的重试时，`retryOf` 指向前次失败的 `run.id`。`sample` 需要实际构建、环境、时段、请求量、采集完整性和结果。项目开启自动核查后，新失败或可信异常才会唤起一次只读核查。缺回执不能证明漏跑。每次回报时一并登记已经确定的下轮时间。 |
| 共用决定 | `shared` 的 `parties` 使用接收方完整项目名。`question` 给出问题、时限 `until` 和不答时的 `fallback`。可加字符串数组 `options`，以及其中一个值作为 `recommended`。用户能改写建议，提交后才生效。`answer.for` 指向问题，`receipt.for` 指向本次决定，另填 `party`。 |
| 一次发布，多项跟进 | 由 CLI 把 `production` 工作和 `batches` 一起登记。各自实测通过后才出现整批取舍。原发布系统回传 `released.builds` 的真实清单。只有发布发生当时放行有效且构建一致，才向已绑定的原会话分别投递核查，业务结果必须各自取证。 |
| 已合入，等外部上线 | 原事项保留 `follow`。原发布方确认线上版本实际包含本项后，由来源端交回 [外部部署凭据](#外部部署凭据)。只读核查只交给已连接的原会话。没有放行、合入或发布动作。 |
| 原端停止 | `stop` 立即关闭相应的本地续派。对原定时用 `for` 指向具体 `scheduled.id` 可只跳过一轮。对 `test` 评审用 `scope` 填 `verification` 可只停验证。界面中如勾选通知，会把改口交给该事项已绑定的原会话。`stopped.for` 指向该停止请求，只有收到原端回报才算已停。已发出的指令不会被 PMC 强制终止，原定时仍要由原调度器处理。 |

**多条告警属于同一工单。** 只有原系统已确认关联时，才给异常的 `run` 或 `sample` 加 `"ticket":{"system":"oncall.example.invalid","id":"INC-42"}`。同一项目、同一处理会话、同一核查范围、同一工单只发起一次核查。相似的标题或相近的时间不能证明是同一故障。来自不同来源的采样和运行仍需独立验收。

**上线几天后才出现 503。** 验收还缺样本且已有外部来源时，负责该项的原会话用 `listening` 登记等待。之后原系统传来同一生产构建、采集完整且有请求的 `issue`，只给该项已绑定的原会话投递一次只读核查。放行时窗只约束发布时刻。已验完、失联、已叫停、原端仍在处理或中途换了接收方，都不凭这条记录自动发起调查。原会话自己记录样本继续使用 `--passive`。独立的长期监控仍由 `watch` 和项目自动核查开关管理。

**复验一轮线上异常。** 核查结论不会自动关闭异常。如果同一版本的异常原因已处理，由原端写 `recheck`。`for` 指向最近一次异常样本，带当前 `rev` 和处理依据 `note`。这只标记复验起点，仍要取得其后约定数量的不同完整时段和真实请求。换版本请用新版本的独立观察事项。

**长期没有回报。** 已接手但连续七天没有新进展，工作台会列入项目的「跟进缺口」，不会据此自动重派。CLI 仍保留接手事实，并以 `silentDays` 标记。明确登记了等待条件的工作按条件跟进。

**约好明天核对一次。** 仅适用于在本机「交给项目会话」且已回报 `started` 的一般委托。原端没有安排、已明确约好复查时间时，执行者用 `event -` 实时写入 `listening`。用独立的等待编号，按实际情况替换时间和内容。

```json
{"kind":"listening","ref":"perf","id":"perf-window-3","at":"2026-06-01T21:00:00+08:00","checkAt":"2026-06-02T09:00:00+08:00","note":"核对早高峰性能报表里同一构建的延迟和请求量"}
```

用 `node pmc.mjs --json show perf` 确认 `item.taskCheck.armed` 为真。主机上的 `serve` 开着即可关浏览器。空闲时每十秒只查库版本，不调用模型。到期仍在等时，只向原项目会话提交一次只读核查。重启会检查已到期的约定。改期用新的实际时间和编号，同一时刻登记多种安排会暂停复查。继续执行、交付、叫停或失联会取消原等待。换了接收会话或目录不投。被动导入、整库回放、过期后才登记的时间均不启用复查。

接手复查时写 `started`，`for` 指向等待编号。查完仍需等待就写新的 `listening`，无需再定时间。交付原委托所需的实际结果时才写 `result`，不填 `for`。原调度、已约好的评审补证和上线观察沿用各自来源。

**同一计划的不同夜晚。** 同一事项每轮用独立的稳定编号。只约定何时启动就只填 `startAt`，到时还没接手会提示核对，只有显式约定的 `due` 才会判回执逾期。任务已启动就不再提供跳过该轮的选项。跳过后仍接手、重复运行或正在核查，不会遮住其他轮次的失败和最早缺回执的计划。实时失败先到、对应登记后到时，按原授权和接收会话再核对。导入、已叫停或已换人的记录不借此派工。迟到的成功记录只补对应轮次。没有新回执不会调用模型或自动补跑。

## 长期委托

侧栏数字是当前已登记的委托数，含暂停。每个 `schedule`、带 `exploreUntil` 的持续改进，以及明确登记了触发规则的一般委托各算一项。同名工作按事项 ID 分开。单次复查、评论跟进、发布后观察和复核不会自动变成长期委托。一轮成功仍继续列出。整项收到停止确认或一般委托交付后移入「已结束」。停后仍有执行证据会重新标出缺口。

用 `node pmc.mjs routines --json` 核对 `current`、`paused` 和 `entries`，可加 `--project 名称` 或 `--at 时间`。只知道周期可以先记录规则，不推算下一轮。以下示例假设已有事项 `night` 和 `lc18`，实际接入用原端事实替换 ID、时间和内容，按 `ingest - --passive` 追加。

```json
{"events":[
  {"id":"terms1","ref":"night","kind":"routine","action":"describe","at":"2026-12-01T08:00:00+08:00","cadence":"工作日 18:00（北京时间）","source":"DSH 原生定时","note":"复查慢查询，保留同负载对照"},
  {"id":"state1","ref":"night","kind":"routine","action":"external","state":"enabled","at":"2026-12-01T08:01:00+08:00"},
  {"id":"out1","ref":"night","kind":"output","artifact":"mr","item":"lc18","note":"增量查询优化","at":"2026-12-01T19:15:00+08:00"}
]}
```

- `describe` 写完整的周期或条件、来源和范围。变化时用新事件更新。原端启停经过核实后才用 `external` 回报 `enabled` 或 `paused`。实际轮次仍用 `scheduled`、`started` 和 `run`。调整记录不改原端。要改实际安排，在事项对话中向已连接的会话明确交办，核实后再回报。
- `output` 用 `item` 指向已登记的工作，独立报告等可改填原始 `evidenceUrl`。类别为 `cr`、`mr`、`report`、`issue` 或 `other`。同一产出沿用同一事项 ID 或固定链接。按事实发生时间滚动七天，每条委托内去重。重试只更新该轮结果，复核结论和运行结果各自保留。没有明确关联时只显示未登记。
- `routine` 的 `pause` 立即拦住 PMC 后续领取、一般委托交接和单次复查。恢复用 `resume`，`for` 必须指向当前 `item.routine.pause.id`。原端仍暂停时本地恢复也不能领取。恢复不补派已过启动时间的轮次或过期复查。暂停不撤回在途工作、不关闭独立异常核查，也不会操作外部定时。跳过一轮仍用 `stop.for`，以原端 `stopped` 确认为准。

### 原端已结束，工作台没有事前登记

从原端取得稳定轮次编号和真实时间后，用 `ingest - --passive` 补一条 `run`。下例中 `for` 是同一轮次的稳定编号，`id` 来自原端的实际运行编号。若已有对应计划就沿用它的编号。重读沿用相同编号。只知道周期或约定时间时不能补报。

```json
{"events":[{"ref":"night","kind":"run","for":"night_slot_184","id":"source_run_184","observed":{"scheduledAt":"2026-12-31T21:35:00+08:00","startedAt":"2026-12-31T21:35:02+08:00"},"at":"2026-12-31T21:35:05+08:00","seenAt":"2026-12-31T22:20:00+08:00","result":"failed","note":"原执行端报告模型已下线"}]}
```

`observed` 提供原定时间和实际开始时间，`at` 是实际结束时间，`seenAt` 是首次读到该回执的时间。它只更新结果和轮次统计，不创建可领取的计划，不自动发起核查。不能用读回时间或约定启动时间倒填 `scheduled.at`。下一轮仍由原端单独登记。

## 外部执行端怎样领取一轮

原端已有独立触发的任务继续回报即可。只有需要多个进程共用容量、争抢同一轮的执行端才使用 `claim`。原端负责时区、日历、暂停状态、选择原会话和实际启动。PMC 不会创建定时任务，也不会扫描历史计划自行领取。

先登记本轮 `scheduled`。在同一事项下，每个预定时刻用独立且稳定的计划 ID。低峰窗口内可灵活安排的任务只填已知的 `due`。有明确约定的启动时刻再填 `startAt`。确认原触发源已停、在途已核清、执行端可用后，由唯一的调度端按当前配置提交以下结构。示例时刻和容量需按实际调整。

```json
{
  "capacity": 2, "validUntil": "2027-01-02T08:00:00+08:00",
  "plans": [
    {"ref":"perf","plan":"perf_0101","from":"2027-01-01T19:00:00+08:00","until":"2027-01-02T02:30:00+08:00"},
    {"ref":"logs","plan":"logs_0101","from":"2027-01-01T19:00:00+08:00","until":"2027-01-02T05:30:00+08:00","paused":true}
  ]
}
```

1. 用 `node pmc.mjs --json claim windows.json --passive` 预检。也可用 `-` 从标准输入读取。`checks` 逐项说明，`selected` 只是预选。预检永远返回 `claimed:false`。只列出本机确认接管的精确 `ref` 和 `plan`。正式的领取请求本身就是授权，包含此前仅被动登记的轮次。
2. 去掉 `--passive` 后，只有 **本次返回 `claimed:true`** 的进程可继续。每次最多领取一轮，优先临近窗口结束的任务。进入窗口的时间含 `from`，不含 `until`，不得早于 `startAt` 或越过 `due`。`validUntil` 是当前容量规则失效时刻。原端按工期算好最晚启动时间，合并同一例行的漏点。同一事项多个窗口同时符合会返回 `overlap`，须由原端明确选择。
3. 领取会写 `delivery` 的 `claimed` 状态。投递前和实际开工前再用 `show` 核对本轮停止请求、已有接手及结果，重读暂停配置，检查实际时间仍早于返回的 `until`。使用返回的 `id` 作为执行端去重号。原端确认入队再写独立的 `delivery`，`state` 填 `queued`。投递不明填 `unknown`。实际接手写 `started`，真实执行结果写 `run`。这三类记录的 `for` 都指向返回的 `plan`，每条另用独立的事件编号。
4. `capacity` 是全库例行总并发上限。领取、入队、投递不明和接手都占一个名额，同一例行不并行。降低上限只影响新领取。失败的 `run` 也释放名额，后续核查独立进行。超时、重启、投递响应丢失均不自动释放。先按原投递号查原端，不能重发。核实取消或未发出且决定跳过本轮时，登记 `stop.for=计划ID`，由原端确认已停后写 `stopped.for=停止请求ID`。不能用成功或失败代替未执行。

## 外部部署凭据

适用于已有合入结果、发布由别处负责、原委托仍要核实线上表现的跟进。只欠报告时直接交付报告，保留已有验证。尚无生产凭据时继续等待。提交已合并、CI 通过、镜像已构建和测试环境可用都不能证明正在生产运行。

先用 `connect` 连接已核实的 `follow` 原会话，只填 `ref`、`session` 和可选 `cwd`。来源端核对运行版本、所含变更和约定的时段数，按事项用 `event -` 交回。下面是示例。实际部署时间用 `at`，后收到的凭据用 `seenAt` 记录首次获知的时间。重送保持原编号。

```json
{
  "id": "deploy-72-cursor", "ref": "cursor", "kind": "deployed",
  "at": "2026-12-18T17:00:00+08:00", "seenAt": "2026-12-18T17:03:00+08:00",
  "change": "merged-35", "rev": "app-72", "env": "production", "windows": 2,
  "evidenceUrl": "https://deployment.example.invalid/72",
  "note": "运行镜像与发布清单一致，所含提交中已核实 merged-35。按约定核对两个高峰时段。"
}
```

只有连接生效后实际发生的新部署才自动交回。原会话用 `started.for` 指向该凭据，按原业务标准回报 `sample`，填实际生产构建、真实流量、时段和采集结果。已在原端登记等待才写 `listening`。普通 `result` 不能代替样本。同一次部署重复报不会多派。构建、所含变更或时段数冲突时先核实。首次回看仍用 `--passive`，无需重做发布或验证。

## 原会话怎样交回评审

`goal=analysis` 和 `goal=test` 都可递交作者评审。只读评审无需测试环境，每份带 `offer` 的快照须明确 `authored: true`。只有获准跟到实测的 `test` 才自动派发补证、修订范围核对和测试接续。后续上线观察另凭真实部署和样本验收。

用 `node pmc.mjs --json show ID` 取当前 `link.origin`。Gerrit 的 `patch` 用 PS 加补丁集编号，GitLab 用完整小写提交号，和构建的 `rev` 分开。若 GitLab 已确认换版但没收到原生事件，先写一条同来源的 `review`，填新 `patch`、`signal: "patch"` 和 `note`。不能根据两个提交号的大小判断先后。

以下是原会话核实后用 `event -` 交回的一条快照。实际使用时替换示例编号、来源、时间和链接。首次接入用 `--passive`。处理评论的最后一轮可将当前快照和各条 `resolved` 放在同一批 `ingest` 中，供程序检查新增信号。

```json
{
  "ref": "cursor", "kind": "review", "signal": "snapshot",
  "id": "cursor-read-2", "at": "2026-06-01T11:30:00+08:00",
  "origin": "gerrit_fa1ee89294faf4e75278f861914353f79b5e460a231a3207d4d3c9b2403f49e8",
  "patch": "PS2", "evidenceUrl": "https://review.example.invalid/c/35/2",
  "open": [], "votes": ["Verified +1"], "authored": true,
  "offer": {
    "why": "翻到末页还会多发一次请求",
    "change": "有下一页游标时才继续",
    "tests": "空页和末页用例通过，尚未部署到测试环境",
    "risk": "旧客户端可能传入空游标",
    "suggestion": "请看兼容旧客户端的分支"
  }
}
```

- `open` 要列出所有未结讨论 ID。未查全不能报空。已回复的 `resolved` 只对应原评论，填 `for`、`origin` 和当时核实的 `patch`。讨论关闭后，在 `handled` 数组逐条填 `id`、`outcome`、`note` 和 `evidenceUrl`。已改用 `changed`，有依据地不采纳用 `declined`。缺少处置依据时只补证。
- 确认是委托人的产出后填 `authored: true`。递交时给出完整 `offer`，暂缓填 `hold` 原因。确认本人看过后用 `reviewed` 对象给出同版 `patch` 和 `evidenceUrl`。其他人的票不能替代。漏传该字段沿用同版凭据，确认撤销时才填 `null`。关闭整条评审写 `closed: true`。
- 只有补证结果时，另写同来源、同版的 `review` 并填 `signal: "evidence"`、`note`、`evidenceUrl` 及 `missing` 讨论 ID 数组或 `handled`。不要附平台字段。原端已安排核查且明确了最早执行时间时，连同 `missing` 填入 `eligibleAt`。到时缺接手回执只提示核查，不重新派工。
- 只有风险仍在且下一步超出委托时，处置结果才用 `needs_decision`。实时接入后由已连接的项目主会话只读判断。项目回报 `started` 和 `result` 的 `for` 都取 `item.review.step`。判断建议不授权修订。缺连接时保留缺口。已有原会话能解决的工作直接推进。
- 确实只有本人能决定时，项目主会话用 `question` 代替 `result`，保留同一 `ref` 和 `for`。填 `note`、至少两项 `options`、其中一个 `recommended` 和不答时的 `fallback`。有真实期限才填 `until`。Inbox 在同一事项展示版本、风险依据和答复选项。点选即记录并通知已连接的项目主会话。要先问清楚可用「追问」，不会记成决定。换版、风险依据改变、超时和叫停会使旧取舍失效。项目收到答复后回报 `receipt`，`party` 为项目名，`for` 为答复 ID。实际处理仍需提交相应版本的证据。

## 轮末检查

已有执行器能提供可信的线程和轮次编号时，在原有的结束回调中调用一次。以下为格式示例。将两个编号换成当前回调的值。先用 `--passive` 观察，需接续时去掉该参数。

```sh
printf '%s\n' '{"threadId":"00000000-0000-4000-8000-000000000002","turnId":"t42"}' | node pmc.mjs --json turn-end - --passive
```

也接收 Codex [notify](https://developers.openai.com/codex/config-advanced/#notifications) 的 `agent-turn-complete` 对象，只使用 `thread-id` 和 `turn-id`。建议原处理器只转这两个编号，不保留消息正文。不要用项目名、会话标题或 Stop 的 `session_id` 代替线程编号。PMC 不安装或修改全局钩子。

`checked` 为当前线程实际匹配的绑定数。`gaps` 里 `reply` 表示原会话尚未答复的项目或事项消息，`start` 表示待核对接手，`result` 表示已接手还缺结果。这里不把同线程的另一轮当作本项完成证据，缺回报时不会重做原任务。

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
- 主机上的 Codex 需支持 `codex queue --thread UUID --message TEXT --resume`。会话发现另用 [Codex App Server](https://developers.openai.com/codex/app-server/) 的 `thread/list`，只列该目录最近 25 条候选。可用 `PMC_CODEX_BIN` 指定程序绝对路径。OpenCode 等执行端也可通过 CLI 回报。
- 可由同机的现有转发器向 `http://127.0.0.1:4317/hooks/gitlab` 或 `/hooks/gerrit` POST 一条原始事件。也可以在路径尾部加 `/lc18` 这类固定事项编号。服务端设置 `PMC_HOOK_TOKEN`，请求带同值的 `X-Gitlab-Token` 或 `X-PMC-Token`。原事件没有可靠实例名时设置 `PMC_REVIEW_HOST`。默认不开启接收。
- 桌面上的「查看会话最近一轮」只查询当前绑定会话的最近一次状态和时间。部分 Codex 版本不支持该查询。其他工作也可能在同一会话进行，查询不会改变事项或触发新的执行。
- 队列返回成功只证明已入队。有警告、超时或异常中断会保留待核对记录。先查原会话，再按实情补录接手或结果。没有后台模型循环。PMC 依靠新事件和明确约定的复查时间推进，看不到未上报的工作。

### DSH 原会话

在连接窗口或本机配置的 `session` 填完整的 `session-UUID`，保留前缀。单独的 UUID 只交给 Codex。主会话和逐项绑定可以选择不同执行端。会话查找和最近一轮查询只支持 Codex。

主机需要提供一个能向 DSH 原会话入队的本地程序。将 `PMC_DSH_BIN` 设为它的绝对路径。在服务、接收平台事件的进程和原会话运行 CLI 的环境中，分别执行 `node pmc.mjs --json doctor dsh`。确认 `executable` 为真后，再用真实委托核实接手。这项检查只看文件，不发消息。

投递程序无命令行参数，标准输入为单行 JSON。沿用本机认证，将 `message` 原文送入指定会话。用 `id` 标记唯一请求，编号可能含有下划线。只在确认同一条消息已被接纳时，向标准输出写一条匹配的 JSON，退出码为 0，标准错误留空。以下两行依次为输入和输出示例。

```jsonl
{"id":"delivery_example","sessionId":"session-00000000-0000-4000-8000-000000000002","message":"核对原委托"}
{"id":"delivery_example","sessionId":"session-00000000-0000-4000-8000-000000000002","queued":true}
```

30 秒内没有匹配回执时，先核对原队列，不自动重发或改投。入队后仍等原会话用 CLI 交回接手和结果。轮末接入使用 `{"threadId":"session-00000000-0000-4000-8000-000000000002","turnId":"t42"}`。周期触发由实际调度端承担，与消息投递分开验收。

## 备份与隔离回放

同一版本可以在独立库中回看已记录的事实，不会启动会话。

```sh
umask 077
node pmc.mjs export > pmc-export.json
node pmc.mjs --db ./recovered.sqlite ingest pmc-export.json --passive
node pmc.mjs --db ./recovered.sqlite status
```

导出含项目、工作、批次、笔记和原始回执，不含本机执行绑定。网页接入上限 4 MiB，更大的文件用 CLI。

## 从源码构建

使用 Node.js 24 和 npm，运行 `npm ci`、`npm run build`、`npm start`。运行包位于 `release/`。`npm run verify` 执行类型检查、构建和测试。Linux 上用 `BROWSER_PATH=/usr/bin/chromium npm run verify:all` 还会在临时目录解压式运行，检查两个浏览器、项目主会话和六项目回看。验收用本机隔离替身，不向真实账号投递。关键选择见 [DECISIONS.md](DECISIONS.md)。

使用支持上述命令的 Codex Linux 客户端时，另可跑 `npm run verify:client`。它为真实 CLI 建临时工作目录和 HOME，用回环端口的固定响应代替模型，验证原线程上下文、评审答复、无人值守复查、无服务警告和重投。不会验证公司 GitLab、模型判断或实际测试环境。

`npm run check:model` 直接对实际判定代码穷举有限的发布、例行和单次复查场景。改变证据、候选构建、放行、撤回、改期、回执先后与重复次数，检查不应通过的不会通过，应接续的仍能接续。它也随常规测试一起运行。
