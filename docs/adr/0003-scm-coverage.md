# 0003 · 交付数字带上来源与覆盖范围

**状态**　已实施。v3 将待合并资格、当前评审人和来源覆盖作为单独的证据处理，后来又允许列表先提供带日期的生命周期事实。[交付资格与覆盖](https://github.com/zxdvd/agent-mission-control/commit/99960904c1260500e77e5adf6e8611f41f8133f4) · [列表与详情分开读取](https://github.com/zxdvd/agent-mission-control/commit/694f0089cc6f794154959ae14419f00bd18cc26b)

**取舍**　GitLab / Gerrit 的列表可以证明某项变更开放或已合并，但详情可能仍在同步，某个来源也可能暂时无权限。观察器分别记录发现范围、按项观察、来源时间与最近成功状态。交付视图根据当前受众和来源筛选，只将开放、详情新鲜且有明确合并资格的本人产物列作待合并。改变账号、项目范围或活动窗口，需按新范围重新建立覆盖。[发现记录](../../internal/ledger/discovery_evidence.go) · [交付查询](../../internal/ledger/delivery.go) · [覆盖范围测试](../../internal/observer/coverage_test.go)

**代价**　工作台会有暂时给不出准确数字的时候。例如首次接入 GitLab，查询待合并可以得到 `items: []` 和 `coverage.confirmed_zero: false`；应显示等待同步或范围未知。只有查询结果明确确认零项，才显示该范围内零项待合并。已保存的历史可以继续查看，超出自动观察窗口的记录可按项刷新。[总览与交付计数测试](../../internal/ledger/overview_test.go) · [SCM 操作说明](../local-scm.md)
