# 0004 · 结合进程证据与 Checkpoint 结算受管执行

**状态**　已实施。Herdr Core 提供终端地址和进程状态，Codex / DSH 提供原生会话身份；PMC 自己记录 Run、Attempt 及其领取的输入。[运行时探测](../runtime-checks.md) · [执行与交接实现记录](https://github.com/zxdvd/agent-mission-control/commit/f7a956b8712f8df70ebc07dc3f9bc64bdc095d29)

**取舍**　进程可以正常退出，却没能把检查结果写回 PMC。直接按退出码勾掉事项会丢失这批输入，也可能掩盖未完成的业务责任。Worker 通过本次尝试的执行上下文提交 Checkpoint，报告做了什么、下一步和哪些输入未处理；调度器结合交接和运行时结果结算所领取的一批。Work 的完成和产物验收另由业务事实支持。[交接写入](../../internal/execution/checkpoint.go) · [输入结算](../../internal/execution/worker.go)

**代价**　运行时回执不明时，相关执行可能停在待核对状态。重试前要核对原进程是否仍活跃及外部是否已有结果，防止再次执行同一动作。旧 Attempt 的迟到交接需要校验身份。有效且标记为未处理的输入会重新排队，已撤回的未处理输入会取消，之后新到的输入留给后续执行。无运行时也能保存排队安排，接手者可以看到阻塞原因。[未知执行核对测试](../../internal/execution/controls_test.go) · [输入与重启测试](../../internal/execution/execution_test.go)
