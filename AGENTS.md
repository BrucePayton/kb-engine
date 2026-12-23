# KBEngine Agent 开发协作规范

本仓库维护 WeKnora 衍生的知识引擎，涵盖文档摄入、解析、检索、引用、Agent 会话和冲突识别。Go 服务在 `cmd/` 和 `internal/`，文档读取器在 `docreader/`，前端在 `frontend/`。CLI 的线协议与测试另见 [cli/AGENTS.md](cli/AGENTS.md)。

## 工作区和并行协作

1. 默认开发与交付分支为 `release/productization-v1`。按用户指定的目标分支工作。只读分析直接查看现有工作区，修改任务从更新后的远端基线创建单独 worktree 和任务分支。

   ```bash
   git status --short --branch
   git fetch origin release/productization-v1
   task_name=retrieval-contract
   task_dir=$(mktemp -d "${TMPDIR:-/tmp}/kbengine-agent.XXXXXX")
   git worktree add --no-track -b "wt/$task_name" "$task_dir/worktree" origin/release/productization-v1
   ```

   每个任务使用简短、唯一的英文短横线任务名。

2. 并行 Agent 先确定各自的文件、层级和共享契约，避免同一文件被同时修改。涉及多个应用的变更，指定一位 Agent 核对服务端、SDK、CLI、MCP、前端及下游消费方的兼容性与实际验收范围。
3. 构建和测试在任务 worktree 内完成。需要启动跨服务联调时使用独立端口、数据库和合成文档。部署和发布从具备对应配置的工作区执行，沿用仓库发布流程和用户授权。

## 项目边界

- HTTP 入口与注册在 `internal/handler/` 和 `internal/router/`，业务逻辑在 `internal/application/`。修改公开字段、枚举或路由时，同步检查 `docs/swagger.json`、`docs/swagger.yaml`、`client/` 以及受影响的调用方。Swagger 通过 `make docs` 生成。
- 数据摄入与检索变更应按路径验证文档解析、任务状态、资料库范围和引用回指。变更面向 DataSupplyChain 或 AskData 的字段时，核对知识库和文档标识、过滤条件、权限及错误行为，并用合成文档通过真实调用入口验收。
- 存储、迁移与索引变更需覆盖实际受影响的数据库模式。涉及 Lite 时检查 SQLite 和全文检索行为。冲突识别证据结构变化须核对 API 文档和下游解析。
- 配置更改沿用模板和现有运行时加载方式。样例和测试数据使用可公开内容，凭据只来自隔离环境。

## 验证和交付

- Go 改动先跑对应包的 `go test`，全量门禁用 `make test`。Swagger 改动运行 `make docs-check`。涉及 Lite 搜索或启动时，参考 CI 的 `go test -tags sqlite_fts5 -count=1 ./tests/lite_smoke/...`。
- 文档读取器改动按 [DocReader 工作流](.github/workflows/docreader.yml) 安装锁定依赖并运行 `uv run --project docreader python -m unittest discover -s docreader/tests -p 'test_*.py' -v`。涉及 Go 客户端时同时检查 `go test ./docreader/client ./docreader/proto` 的环境前提与结果。
- 前端在 `frontend/` 使用 `npm ci`、`npm test`、`npm run type-check` 和 `npm run build`。涉及 macOS Seatbelt 测试且遇到路径权限差异时，使用系统默认临时目录复验。
- 交付前检查 `git diff --check`，汇报改动范围、受影响的调用契约、验证命令和结果。标明测试使用的运行模式、依赖，以及失败、跳过或未执行项。
- 提交、合入和推送遵循本次任务已获得的明确授权。获得授权后验证目标分支和远端最新提交，沿用仓库提交风格，保留其他改动与基线历史。冲突在任务 worktree 解决并重新验证，推送后核对远端提交号。
- 交付完成且工作区干净后，用 `git worktree remove` 清理本任务 worktree。确认任务分支已合入目标分支后用 `git branch -d` 清理。
