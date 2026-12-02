# 用本机 glab 或 SSH 纳管个人 MR / CR

在运行 `pmc-server` 的系统账户中配置来源。GitLab 和 Gerrit 可以分别启用，默认使用 HTTP。glab 使用本机已有登录，支持实例根域名和自定义端口。带路径前缀的 GitLab 实例请使用 HTTP 方式。下面的主机名、账户和 SSH 别名均为示例，实际值只在本机配置。

## 在网页设置来源

1. 在 **设置** 打开 SCM 配置。分别启用所需的来源，填写浏览器里的实例根地址、用于筛选本人交付的账户，以及可选的项目范围。Gerrit 还需要运行服务的系统账户已配置好的 SSH 别名。GitLab 使用该系统账户在目标实例上的 `glab` 登录。网页配置中的 GitLab 实例使用 HTTPS，本机回环测试可用 HTTP。请求由本机 glab 发起，应选择受信任的实例及其跳转地址。
2. 设置三种间隔。Discovery 用于发现本人发起或待本人评审的变更，Watch 用于刷新仍在进行的变更，Terminal 用于刷新已合并、已关闭等终态变更。例如可分别填写 `15m`、`5m`、`1h`。
3. 运行只读测试，查看每个来源的结果。保存后，用同一数据库重启 `pmc-server`。回到 **设置** 查看正在运行的来源，再到 **代码交付** 核对首次观察的时间和记录。取消编辑会丢弃草稿。
4. 停用某个来源时，关闭对应开关并保存、重启。要重新使用环境变量部署，在设置中恢复环境配置并重启。

网页保存的是整个 SCM 配置，包括 GitLab、Gerrit 和三个间隔。单个间隔留空时使用启动环境中的对应值，再回退到默认值。各实例的可执行文件路径仍从服务环境读取。只用环境变量部署时，可继续使用原有 HTTP 方式。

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

重启已配置的本地服务，在 **代码交付** 点 **刷新缓存**，然后查看 **我的交付** 和 **待我评审**。打开一条已知记录，核对原链接、当前修订及观察时间。也可以通过 CLI 查看同一份数据：

```sh
./bin/pmc discovery status --json
./bin/pmc discovery refresh --json
./bin/pmc delivery --audience mine --merge open --json
./bin/pmc delivery --audience review --merge open --json
```

刷新请求会登记后台检查。等 `discovery status` 显示完成后再看结果。用 `--platform gitlab` 或 `--platform gerrit` 分别核对两个来源。例如，`pmc delivery --platform gitlab --audience mine --view ready --json` 返回 `coverage.confirmed_zero: true` 时，表示已核实该范围内待合并数量为零。首次同步、权限不足或分页中断时，可查看 `coverage.state` 和上次成功时间。要查看已经移出评审队列的记录，可在 **全部纳管** 搜索或按原产物 ID 打开详情。

只读观察通过 `glab api` 的 GET 请求或 SSH 的 `gerrit query --format=JSON` 完成。公司 Mac 还需本机验证 CLI 版本、登录账号、VPN/网络、SSH 主机信任、项目可见范围和该 Gerrit 版本实际返回的字段。
