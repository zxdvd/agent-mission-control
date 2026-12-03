# 用本机 glab 或 SSH 纳管个人 MR / CR

在运行 `pmc-server` 的系统账户中配置来源。GitLab 和 Gerrit 可以分别启用，默认使用 HTTP。glab 使用本机已有登录，支持实例根域名和自定义端口。带路径前缀的 GitLab 实例请使用 HTTP 方式。下面的主机名、账户和 SSH 别名均为示例，实际值只在本机配置。

## 在网页设置来源

1. 在 **设置** 打开 SCM 配置。分别启用所需的来源，填写浏览器里的实例根地址、用于筛选本人交付的账户，以及可选的项目范围。Gerrit 还需要运行服务的系统账户已配置好的 SSH 别名。GitLab 使用该系统账户在目标实例上的 `glab` 登录。网页配置中的 GitLab 实例使用 HTTPS，本机回环测试可用 HTTP。请求由本机 glab 发起，应选择受信任的实例及其跳转地址。
2. 设置最近活动窗口（默认 **60 天**）和三种检查间隔。窗口以 GitLab 或 Gerrit 记录的最后更新时间为准。Discovery 用于发现本人发起或待本人评审的变更，Watch 用于刷新仍在进行的变更，Terminal 用于刷新已合并、已关闭等终态变更。例如可分别填写 `15m`、`5m`、`1h`。
3. 运行只读测试，查看每个来源的结果。保存后，用同一数据库重启 `pmc-server`。回到 **设置** 查看正在运行的来源，再到 **代码交付** 核对首次观察的时间和记录。取消编辑会丢弃草稿。
4. 停用某个来源时，关闭对应开关并保存、重启。要重新使用环境变量部署，在设置中恢复环境配置并重启。

网页保存的是整个 SCM 配置，包括 GitLab、Gerrit、活动范围和三个间隔。活动范围可填写小数天。活动范围或单个间隔留空时使用启动环境中的对应值，再回退到默认值。各实例的可执行文件路径仍从服务环境读取。只用环境变量部署时，可继续使用原有 HTTP 方式。

## 自动纳管的时间范围

首次发现会在来源端按最后更新时间查询开放、已合并的 MR 和 CR。一个一年前创建、昨天有新活动的变更可以进入队列。增量发现保留分页和游标重叠，并始终取游标界限与滚动窗口中较晚的一项。停机超过窗口后，恢复时只查询最近窗口。来源拒绝时间条件或返回无法确认时间范围的数据时，本轮显示未覆盖，保留上次成功记录。

超出窗口的产物仍可在 **全部纳管** 查到，历史详情和已有证据保留。后台通常会停止周期性读取详情及由该产物触发的自动跟进。打开已保存的详情可读取缓存，需要从来源核对某一项时可在详情内显式刷新。符合当前账号、项目和发现条件的产物有新活动后，发现任务会将其重新纳入观察。仅手工登记、且不在发现范围内的产物可按项刷新。

活动窗口随网页设置保存，在以同一数据库重启服务后生效。改变窗口会重新发现当前范围，在同步确认前不会把旧范围的计数当作当前结果。环境变量部署可用 `PMC_SCM_HISTORY` 指定时长，例如 `1440h` 表示 60 天。已有的有效配置继续使用。

## 等 GitLab MR 合入后接回原工作

把处于「仅观察」模式的 MR 关联到 Work。GitLab 详情确认它仍开放后，在工作详情的「关联产物」中点这条 MR 旁的「合入后核对工作」。也可以让 Manager 安排。使用 CLI 时，分别传入 Work 和产物的 PMC 记录 ID。

```sh
pmc schedule add --work W_123 --when-gitlab-merged A_456
```

这项等待会随数据库保存。Watch 会按已有间隔读取该 MR。若详情确认 MR 在上一次开放观察和登记等待之间已合入，安排会结束，并在详情保留合入时间与登记时间。原 Work 不会因此新增执行。

若合入发生在登记之后，PMC 为原 Work 排入一次只读核对。如果原 Work 已有执行，这次核对会等它结束。等待合入时可以暂停、恢复。核对入队后，可以查看最新状态并显式撤销尚未执行的核对。旧页面遇到版本冲突会重新读取安排。旧版暂停操作已经撤销的核对会保留撤销记录。核对回执和已有的下一步可在工作详情查看。部署和验收仍以各自的证据为准。

## 等 Gerrit CR 合入后核对原工作

在 Work 的关联产物中，对已由 Watch 确认开放的「仅观察」CR 选择「合入后核对工作」。Manager 和 CLI 也可登记同一项等待。

```sh
pmc schedule add --work W_123 --when-gerrit-merged A_456
```

Watch 读取原 CR 的 `MERGED` 详情。REST 采用 `submitted`，SSH 采用当前 patch set 中唯一有效的 `SUBM +1` 的 `grantedOn`。两种方式都要求能区分合入和登记所在的秒。登记前合入会留下未派工原因，登记后合入会在原 Work 的执行历史中留下单次只读回执。服务重启后可以继续等待，也可以显式撤销尚未处理的核对。

Gerrit 上游 `v3.9.0` 和 `v3.13.0` 的标准提交路径都在当前 patch set 写入 `SUBM +1`。SSH 查询用 `--current-patch-set` 将这组审批放入 `currentPatchSet.approvals`，其中 `grantedOn` 以 Unix 整秒输出。源码核对覆盖这两个发行版，实际实例字段以详情返回为准。[v3.9.0 提交](https://github.com/GerritCodeReview/gerrit/blob/v3.9.0/java/com/google/gerrit/server/submit/SubmitStrategyOp.java#L334-L365) · [v3.9.0 SSH 查询](https://github.com/GerritCodeReview/gerrit/blob/v3.9.0/java/com/google/gerrit/server/query/change/OutputStreamQuery.java#L313-L318) · [v3.13.0 提交](https://github.com/GerritCodeReview/gerrit/blob/v3.13.0/java/com/google/gerrit/server/submit/SubmitStrategyOp.java#L337-L368) · [v3.13.0 SSH 查询](https://github.com/GerritCodeReview/gerrit/blob/v3.13.0/java/com/google/gerrit/server/query/change/OutputStreamQuery.java#L326-L357) · [时间编码](https://github.com/GerritCodeReview/gerrit/blob/v3.13.0/java/com/google/gerrit/server/events/EventFactory.java#L565-L576)

SSH 开放基线和合入详情都需要来自已配置实例的变更 URL。有等待或待处理的回执时，Watch 再按同一变更查询合入索引，区间从 `grantedOn` 所在秒的 `.000` 到 `.999`，包含两端。只有来源、变更编号、项目、分支和 Change-Id 都一致且结果页只有一条合入记录时，才采用详情里的提交时间。索引根据 NoteDb 提交注记的时间匹配区间。Gerrit 2.10 和 2.11 可以先写入提交审批再排队合入，标准发行版缺少这个索引查询，仍可查看普通详情。[v3.9.0 索引时间](https://github.com/GerritCodeReview/gerrit/blob/v3.9.0/java/com/google/gerrit/server/notedb/ChangeNotesParser.java#L600-L609) · [v3.13.0 索引时间](https://github.com/GerritCodeReview/gerrit/blob/v3.13.0/java/com/google/gerrit/server/notedb/ChangeNotesParser.java#L622-L631) · [v2.11.12 排队行为](https://github.com/GerritCodeReview/gerrit/blob/v2.11.12/Documentation/rest-api-changes.txt#L4127-L4140)

缺少提交时间、落在登记同一秒、对象不符、SSH 查询不支持或记录互相矛盾时，PMC 保留等待。`lastUpdated` 只用于核对最近活动和检查提交时间是否合理。公司实例的实际字段和查询支持情况需在该实例上验证。[Gerrit 详情字段](https://gerrit-review.googlesource.com/Documentation/rest-api-changes.html#change-info) · [SSH 审批字段](https://gerrit-review.googlesource.com/Documentation/json.html#approval) · [查询边界](https://gerrit-review.googlesource.com/Documentation/user-search.html#mergedafter)

## 环境变量部署

| 环境变量 | GitLab | Gerrit |
| --- | --- | --- |
| 传输方式 | `PMC_GITLAB_TRANSPORT=glab` | `PMC_GERRIT_TRANSPORT=ssh` |
| 浏览器里的实例根地址 | `PMC_GITLAB_URL=https://gitlab.example.invalid` | `PMC_GERRIT_URL=https://review.example.invalid` |
| 用于发现和匹配评审人的账户 | `PMC_GITLAB_USER=my-login` | `PMC_GERRIT_USER=my-login` |
| 本机认证 | 已对该实例登录的 `glab` | `PMC_GERRIT_SSH_ALIAS=review-test`，使用已配置并已核对主机身份的 SSH 别名 |
| 指定可执行文件（可选） | `PMC_GLAB_BIN`，默认为 `glab` | `PMC_SSH_BIN`，默认为 `ssh` |
| 限定项目（可选） | `PMC_GITLAB_PROJECTS` | `PMC_GERRIT_PROJECTS` |

SSH 别名决定登录主机、端口和 SSH 用户。浏览器地址用于产物链接，`PMC_GERRIT_USER` 是 Gerrit 查询和匹配时使用的账号。两个账号字段请分别使用对应服务识别的登录名。项目范围为逗号分隔的项目路径。服务启动前确认其运行账户能使用已有的 CLI 登录或 SSH agent 和主机配置。无需在 PMC 中登记 token 或私钥。

## 从正常入口验收

重启已配置的本地服务，在 **代码交付** 点 **刷新缓存**，然后查看 **我的交付** 和 **指派给我评审**。打开一条已知记录，核对原链接、当前修订及观察时间。也可以通过 CLI 查看同一份数据：

```sh
./bin/pmc discovery status --json
./bin/pmc discovery refresh --json
./bin/pmc delivery --audience mine --merge open --json
./bin/pmc delivery --audience review --view open --json
./bin/pmc delivery --audience review --view open --personal-review reviewed --json
```

指派给我评审的默认队列会排除当前版本已登记本人审批或外部评审已满足的变更。在「筛选 → 我的评审」中可单独查看已审或新版本待重审的变更。Gerrit 的提交条件和 PMC 独立审查结果分别展示。

刷新请求会登记后台检查。等 `discovery status` 显示完成后再看结果。用 `--platform gitlab` 或 `--platform gerrit` 分别核对两个来源。例如，`pmc delivery --platform gitlab --audience mine --view ready --json` 返回 `coverage.confirmed_zero: true` 时，表示已核实该范围内待合并数量为零。首次同步、权限不足或分页中断时，可查看 `coverage.state` 和上次成功时间。要查看已经移出评审队列的记录，可在 **全部纳管** 搜索或按原产物 ID 打开详情。

只读观察通过 `glab api` 的 GET 请求或 SSH 的 `gerrit query --format=JSON` 完成。公司 Mac 还需本机验证 CLI 版本、登录账号、VPN/网络、SSH 主机信任、项目可见范围和该 Gerrit 版本实际返回的字段。
