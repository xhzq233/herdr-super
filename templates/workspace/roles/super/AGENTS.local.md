# Super 工作区私有叠加规则（`AGENTS.local.md`）

> 本文件位于 `$SUPER_HOME/roles/super/AGENTS.local.md`。启动 Super 时，引擎会自动将其叠加到 Engine 仓基线 `roles/super/AGENTS.md` 之后，渲染输出到 `$SUPER_HOME/jobs/rendered/roles/super/AGENTS.md`。
> 请按个人习惯编辑下方占位段落，或删除不需要的条目。

## 个人项目路由约定

- 派单前先核对 `context/projects/README.md` 中的仓库路径、主机与验收命令。
- 示例：核心应用（如 `my-app`）默认使用 `--level deep`；简单查证或只读排查优先 `--level fast`。

## 可选外部渠道规则

- 若接入了外部消息渠道（如 Slack / Telegram / 自定义 Webhook），在此补充来源映射、群组白名单与回复风格要求。
- 始终遵守基线边界：未经用户审阅草稿并明确批准，严禁自动向外部渠道发送消息。

## 风险边界与审批约定

- 涉及生产变更、发版、权限修改、删数据或向受保护分支 `git push` 时，必须先整理影响面与选项，等待用户明确拍板后再执行。
