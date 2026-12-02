# 0001 · 由一个自托管服务持有工作区

**状态**　已实施。v3 首次提交就确定了 Go HTTP 服务、本地 SQLite 和独立 CLI，并将自动运行时与 SCM 接入列为可选能力。[起始 README](https://github.com/zxdvd/agent-mission-control/blob/3e4ddeeae19003dfec10ca610150bc0c7b78e084/README.md)

**取舍**　人可以从浏览器安排工作，另一个终端里的 Agent 可以交付结果，再由下一次会话接手。如果每个终端各存一份任务清单，接手者就需要先合并记录。PMC 让客户端通过同一 HTTP 服务读写，SQLite 保存持续责任和交接。即使服务主机没有运行时，外部 Agent 也能登记产物并留下下一步。[HTTP 客户端](../../internal/cli/client.go) · [手工交接读取测试](../../internal/ledger/overview_test.go)

**代价**　客户端依赖服务可达。同一个数据库文件由一个服务进程持有，升级需保持迁移顺序。恢复旧快照时，外部进程或变更可能已经前进，因此恢复标记暂缓自动派工，待核对后显式恢复。集成设置单独保存在主机文件中，迁移工作区时另行处理。[服务启动](../../cmd/pmc-server/main.go) · [备份实现及恢复标记](../../internal/platform/backup.go) · [备份操作](../../README.md#backup-and-restore)
