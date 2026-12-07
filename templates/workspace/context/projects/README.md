# 项目索引 / Projects Index

在此维护你的常用项目清单，供 Super 派单确定 `--cwd` / `--machine`，以及供 Worker 开工前核对测试与验收门禁。

| 项目 | 路径 | 主机 | 测试/验收 | 详情页 |
| --- | --- | --- | --- | --- |
| `my-app` | `~/dev/my-app` | `local` | `make test` | `context/projects/my-app.md` |
| `my-service` | `~/dev/my-service` | `dev-box` | `pytest -q` | `context/projects/my-service.md` |

## 使用说明

- **主机**：与 `super.json` 中的 `local_machine`（默认 `local`）一致表示本机仓库；填写 SSH 别名（如 `dev-box`）表示远端仓库，派单时传 `--machine <主机>`。
- **详情页**：对依赖复杂、有特殊分支约定或发布约束的项目，新建 `context/projects/<项目名>.md` 记录现态信息。
- 只保留当前活跃项目与有效验收命令，过时内容直接删除。
