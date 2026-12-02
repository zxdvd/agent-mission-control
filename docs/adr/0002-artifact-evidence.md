# 0002 · 产物可独立登记，验证绑定具体版本

**状态**　已实施。最初的目标就允许 Agent 从 PMC 外登记交付，交付账本随后实现了独立产物、显式关系与版本化验证。[初始目标](https://github.com/zxdvd/agent-mission-control/blob/3e4ddeeae19003dfec10ca610150bc0c7b78e084/README.md) · [账本落地](https://github.com/zxdvd/agent-mission-control/commit/f7a956b8712f8df70ebc07dc3f9bc64bdc095d29)

**取舍**　同一条 MR 可以先被发现，后来才归入某项工作，也可能被另一项发布工作引用。把 MR 作为某张任务卡的附件，会让引用、产出和跟进责任混在一起。PMC 给 Artifact 独立身份，用 `produces`、`related`、`reference` 和 `covers` 描述它与 Work 的关系；只有产出关系进入该 Work 的产出计数。切换到 `managed` 时，还要选一个主要跟进对象，可为产物自身或指定 Work。[产物与关系](../../internal/ledger/artifact.go) · [改绑后队列身份](../../internal/execution/rebind_test.go)

**代价**　查询“评审是否仍然有效”需要比较验证对象、修订、适用的基线和范围。假设一次独立评审核对的是 MR 的 A 版，后来推送 B 版，原结论作为历史保留；若仅检查了部分差异，展示其有限范围。发布工作引用产物时，同样要核对部署证据实际覆盖的对象和版本。[适用性判定](../../internal/ledger/verification.go) · [历史评审、独立评审与部署覆盖测试](../../internal/ledger/ledger_test.go)
