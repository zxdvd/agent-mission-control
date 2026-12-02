# 在测试会话中使用飞书 Manager

PMC 可以在 Mac 上通过长连接接收飞书消息，并把执行结果回复到原消息。可单独启用此集成。已有的网页 Manager、SCM 观察和 CLI 都可以独立使用。

## 准备专用应用

1. 在获准测试的租户创建单独的企业自建应用，启用机器人能力。为 PMC 使用独立的 App ID 和 App Secret；现有 Super Bot 可以继续使用自己的应用和连接。
2. 在事件订阅里选择长连接，订阅 `im.message.receive_v1`。为应用开通读取发给机器人的单聊消息和以机器人身份发送消息的权限。群内普通文字免 @ 还需要允许机器人接收所在群的**全部消息**，并将机器人加入该测试群。需要入站确认表情时，开通添加消息表情回复的权限。发布应用并确认测试用户、群及权限审批已生效。
3. 在启动 `pmc-server` 的本机环境提供 `PMC_FEISHU_ENABLED=1`、`PMC_FEISHU_APP_ID` 和 `PMC_FEISHU_APP_SECRET`。通过自己的本机凭证管理方式注入密钥。需要在消息持久接收后添加简短确认时，可设置 `PMC_FEISHU_ACK_EMOJI=OK`（使用该租户支持的表情类型）。留空即跳过确认表情。PMC 默认关闭此连接。长连接由本地服务发起，不需要公网回调地址。

## 绑定并验收

在网页 **Manager** 选择执行方式及可选的运行目录。只有 Codex 的主机选择 **Codex · Herdr Core**。生成有效期 10 分钟的一次性配对口令，把显示的完整命令发送到要绑定的测试群，或由你主动向 Bot 发私聊。PMC 从该消息获取会话身份。建议选择成员都被允许向这个 Manager 派发任务的测试群。

在绑定的会话中发送一条普通文字，再回到网页 Manager 打开对应执行。有运行资源时可以看到执行状态和 checkpoint。检查结果是否回到原消息，并与网页上的执行记录一致。执行确认失败或取消时，机器人会回复简短状态和 Run ID；人工核对重试成功后，可收到同一输入的最终结果。未启用运行时或有待核对的冲突时，到 Manager 查看排队原因。重投同一条入站消息会沿用原执行；短暂发送失败会使用同一个回复标识重试。超过飞书的去重时间范围后，PMC 停止自动重发，可用 `pmc feishu status --json` 查看待发送和已放弃的回复数，并在 Manager 查看原执行。测试结束后可以在 PMC 中解除绑定。

同样的绑定操作也可以从 CLI 完成。生成口令后，将返回的 `command` 原样发给专用 Bot。用 `bindings` 查看绑定 ID 和当前版本，解除时把它们代入最后一行。

```sh
./bin/pmc feishu status --json
./bin/pmc feishu pair --label '个人测试会话' --profile codex --json
./bin/pmc feishu bindings --json
./bin/pmc feishu unbind BINDING_ID --revision REVISION
```
