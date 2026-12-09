# Workspace Context / 个人工作区上下文

本目录存放只属于个人工作区（`$SUPER_HOME`）的项目索引、主机拓扑与协作约束，与公开/共享的 `herdr-super` Engine 仓库彻底分离。  
This directory stores private workspace context (project catalog, host topology, and working conventions) inside `$SUPER_HOME`, completely separate from the shared `herdr-super` engine repository.

## 如何接入 `AGENTS.md` / How `context_files` Works

- `super.json` 默认配置：
  ```json
  "context_files": [
    "context/README.md",
    "context/projects/README.md",
    "context/infra/README.md"
  ]
  ```
- 每次 `team` 渲染 Super 角色指令（`$SUPER_HOME/jobs/rendered/roles/super/AGENTS.md`）时，引擎会解析 `context_files` 中的条目（支持相对 `$SUPER_HOME` 路径、绝对路径与 `~` 展开），仅保留**磁盘上实际存在**的文件，去重后自动追加为 `## Workspace Context 入口` 列表。
- 如需增加自定义文档，直接把路径加入 `super.json` 的 `context_files`；如需彻底关闭自动注入，将其设为 `[]`。

## 推荐结构 / Recommended Layout

- `context/projects/README.md`：常用项目表、路径、主机、验收命令及可选单项目详情页（`context/projects/<name>.md`）。
- `context/infra/README.md`：本机与 SSH 远端主机拓扑、常用目录与操作边界。

## 维护原则 / Maintenance Rules

- **只留现态（Current state only）**：只记录当前有效的项目、目录和约束；过时内容直接删除，历史回溯交给个人 Workspace 仓库的 Git 记录，不写流水账。
- **不存明文密钥（No plaintext secrets）**：切勿写入密码、Token、API Key 或私钥，仅记录环境变量名或凭证管理方式。
