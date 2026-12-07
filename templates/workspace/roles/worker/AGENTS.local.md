# Worker 工作区私有叠加规则（`AGENTS.local.md`）

> 本文件位于 `$SUPER_HOME/roles/worker/AGENTS.local.md`。启动 Worker（`agy` 或 `claude`）时，引擎会自动将其叠加到 Engine 仓基线 `roles/worker/AGENTS.md` 之后，渲染输出到 `$SUPER_HOME/jobs/rendered/roles/worker/AGENTS.md`。
> 请按个人与团队习惯编辑下方占位段落，或删除不需要的条目。

## 仓库规范与开工检查

- 开工前先读目标仓库自身的 `AGENTS.md` / `README.md`，以及 `context/projects/` 中对应的项目页。
- 改动严格围绕当前 Thread 目标，保持 diff 精简，不顺手修改无关模块。

## 测试与验收门禁

- 交付前按项目约定运行单元测试、类型检查或构建命令，并在最终回复中附上可复现的验证命令与结果。
- 若存在因环境限制未能执行的验证项，必须明确写清原因与未覆盖范围。

## Git 与推送边界

- 独立改动验证通过后按约定本地 `commit`（只 add 本次修改的文件）。
- 未获明确授权前，不执行 `git push`、强推、合并主分支、发布或操作线上服务；需要放行时写明改动摘要与选项停下等待 Super 指示。
