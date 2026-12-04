# 0005 · Web Manager 为对话、工作区操作和委托分别记录结果

**状态**　已实施。这是 v3 后续引入的设计。Web Manager 先保存可恢复的对话，随后通过操作目录接入工作区 API 与浏览器动作。[持久对话与按需派工](https://github.com/zxdvd/agent-mission-control/commit/6728345001a5772e6889fd1bd5474612c67b6f93) · [工作区操作](https://github.com/zxdvd/agent-mission-control/commit/4feadbe77e5f44f1679cd55ff9878f7fc86ad101)

**取舍**　“这条 CR 怎么样”和“请接手这条 CR”可能指向同一对象，只有后一句委托了执行。网页与配对私聊的全局 Manager 共用一个 DSH ACP 会话。DSH 保存原生上下文，PMC 保存可见对话与实际业务、投递回执。每轮只发送本轮消息和必要的业务事实；显式引用按原轮次核对。改变物理工作目录会建立新的原生会话。已可能送达的 prompt 在中断后不自动重发。明确的工作区操作沿用相应领域合同；浏览器导航和填写凭据交给当前浏览器。受理新的工作委托时，Work、Run 及该轮委托结果一起提交，回复中的进度以保存的回执为准。[对话服务测试](../../internal/managerchat/service_test.go) · [操作目录](../../internal/managerops/catalog.go)

接手时，Manager 从总览读取仍待本人决定的问题，同时从个人评审队列读取当前指派给本人的变更和原链接。两个来源独立计数。评审队列的覆盖状态决定能否确认零项，读到的待评审记录在部分覆盖时仍然有效。生成这份摘要只查询 PMC 已保存的记录。[接手摘要回归](../../internal/managerchat/overview_reviews_test.go)

**Work 答复风格**　旧方案要求 root 发布，普通服务账号无法维护。对同一工作区的非敏感措辞偏好，这项管理成本超过了隔离收益。启用后，默认由普通服务账号在自己的数据目录显式发布；已有管理员只读目录仍可沿用。同账号 Worker 技术上可以改文件。偏好仅供 Manager 在 Work 只读问答已有的一次模型调用中调整措辞，不作为 Worker 执行指令或授权，也不从聊天自动积累记忆。[使用、迁移与回滚](../../README.md#work-reply-preferences)

**代价**　要维护对话轮次、引用目标和实际动作的关联。确认期间目标版本改变，需要重新核对；中断的写操作保留待核对结果，避免重放。新增工作区路由也需在 Manager 目录和 CLI 中保持可达，专用传输的例外由覆盖测试明确列出。[操作中断和版本测试](../../internal/managerchat/domain_test.go) · [路由覆盖](../../cmd/pmc-server/manager_operations_catalog_test.go) · [CLI 覆盖](../../internal/cli/manager_operations_test.go)
