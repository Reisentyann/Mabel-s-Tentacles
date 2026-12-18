# Orchestrator Contract（mcp-server-go）

> 本文是编排机（mcp-server-go）的**契约**：调用方可以依赖什么、必须遵守什么。
> 记录的是代码**当前实际行为**（基于 dev `38113e5`），不是设计愿景。
>
> - MCP 工具清单与入参 → 见 [`MCP服务规范.md`](../MCP服务规范.md)。
> - 检索语法 → 见 [`检索契约.md`](../检索契约.md)；权限 → 见 [`权限设计.md`](../权限设计.md)。
> - 模块概览 → 见 [`编排机.md`](../模块/编排机.md)。
> - **改契约的顺序：先改本文 → 再改代码 → 再改调用方。**

---

## 1. 职责

**唯一可部署的服务**：同一个进程对外提供 MCP 和 HTTP，对内把描述机、索引机、管理机、混沌机串成一条管线——
事件进来，事实落库，索引喂饱，调用方拿回执。

编排机的数据在这些地方：

| 内容 | 位置 |
|---|---|
| 全部表结构与 SQL | `internal/repo/`（建表在 `database/init.sql`，迁移在 `internal/repo/schema.go`） |
| 文件元数据 | `file_metadata` 表，编排机是主要写入者 |
| 用户、令牌、操作记录等 | `users`、`token_blacklist`、`operations`、`commands` 等表 |
| 索引 | 内存中唯一的 indexer 实例（启动时重建） |
| 事件队列 | 内存 channel，默认容量 256，**不落盘** |
| 配置 | `config.dev.yml`（入库）/ `config.prod.yml`（不入库） |

**形态**：`mcp-server-go/`，`cmd/server/main.go` 构造并注入一切。前端 `frontend/`（Vue 3 管理台）调它的 HTTP API。

---

## 2. 快速开始

```powershell
# 本地开发（Windows / PowerShell 7），在仓库根目录
./start-dev.ps1
```

部署方式见 [`部署指南.md`](../../部署指南.md)。对外入口：

- MCP：`/sse` + `/message`（SSE 传输，需要 agent key）
- HTTP：`/api/*`（JWT 或静态 token），健康检查 `GET /health`
- 短链下载：`GET /d/{code}`

---

## 3. 结构

```
mcp-server-go/
├── cmd/server/      装配入口：构造注入 → 启动恢复 → RebuildIndex → 开服 → 优雅关停
├── core/            编排机本体
│   ├── orchestrator.go  门面：事件队列 + worker
│   ├── executor.go      统一执行器：读盘 → 分析 → 合并 → Upsert → 喂索引
│   ├── describe.go      模型写 llm 字段（同步）
│   ├── search.go        检索：索引优先 → SQL 降级；启动重建
│   ├── maintenance.go   修改 / 移动的维护门面（持久任务）
│   └── delete.go        软删
├── internal/api/    HTTP handler
├── internal/mcp/    MCP 服务面（工具、Prompts、Resources、鉴权）
├── internal/tools/  每个 MCP 工具一个目录
├── internal/repo/   SQL 与表结构，实现 manager.Store
├── internal/search/ 条件解析、SQL 兜底检索
├── internal/authz/  授权（public / private 两级）
└── internal/config、logging、service
```

---

## 4. 数据流向

### 4.1 写文件（异步）

```
MCP 工具 / HTTP ──► 管理机写盘（同步，失败直接报错）
        │
        ▼
Submit(事件) ──► 立即返回给调用方
        │
        ▼  worker
executor：盘上重读 → describer.Analyze → 读旧 attributes → MergeResults
        → 单次 Upsert file_metadata → Sink.Update 喂索引
```

- **事件不带文件内容**，worker 处理时重新读盘，所以同一文件连续写只对最后一次负责。
- 读旧 attributes 目前用 `describer.AttrsFromJSON`（`executor.go:96`），JSON 损坏时会当成空 map 合并写回，见第 9 节第 5 条。
- **队列满就丢弃事件并告警**，文件已经在盘上，描述靠管理机 T2 巡检补上。
- 所以 agent 写完立刻搜，**可能还搜不到**（最终一致）。

### 4.2 修改 / 移动（维护门面）

```
ModifyFile / MoveFile ──► 先记录持久维护任务 ──► 调管理机改文件
        ──► 统一重分析 + 刷索引 ──► 任务完成
```

重启后 `RecoverMaintenanceClaims` / `RetryMaintenance` 接着做完没完成的任务。

### 4.3 模型写描述（同步）

```
describe_file / PUT /api/files/metadata
    ──► Describe ──► llm.LLMStore 校验 ──► Commit ──► Upsert ──► 喂索引 ──► 返回被拒的键
```

### 4.4 检索

```
search_files / GET /api/files/search
    ──► ParseConditions ──► Index.Query ──► uuid ──► LocateMany 取件 ──► 过滤软删 / 权限 ──► 排序分页
                         └─ 索引不可用 ──► SQL 降级（只支持全 And 的 eq / in）
```

字段目录：`list_index_fields` / `GET /api/index/fields` → `IndexCatalog`。

### 4.5 删除

`Delete` 软删（`is_deleted = true`），描述和谱系保留，喂索引 `Update(uuid, nil, nil)`。

### 4.6 启动

```
构造 repo / indexer / Orchestrator / Manager ──► BindManager
    ──► RecoverPendingMoveOps ──► RecoverPendingIntakes
    ──► RebuildIndex（失败只告警，检索降级 SQL）
    ──► Start worker ──► 开放 HTTP / MCP
```

---

## 5. 对外接口一览

**MCP 工具**（权威清单见 `MCP服务规范.md`）：

- 文件：`write_file` `read_file` `patch_file` `modify_data_file` `copy_file` `move_file` `delete_file` `stat_file` `list_data_files`
- 目录：`create_directory` `create_child_directory` `list_directory` `write_directory_file`
- 描述与检索：`analyze_file` `describe_file` `search_files` `list_index_fields`
- 运维：`audit_files` `execute_command` `get_results`
- 混沌机：按注册表自动生成（`mabel_quote` `pseudo_random` `true_random` `jm_comic`）

**HTTP**：路由全部在 `internal/api/router.go`，分三档：公开（健康检查、登录、短链）、`requireAuth`（文件、检索、目录）、`requireAdmin`（回填、审计、用户、组、agent key、目录导入）。

---

## 6. 调用方必须遵守

- **HTTP handler 和 MCP 工具只做参数归一、鉴权、调门面**，业务流程放 `core/`，不要在入口里自己拼。
- **不越权**：不绕过管理机碰文件系统，不绕过 repo 写 SQL，不绕过描述机造 `cod-*` 字段。
- **所有写 `file_metadata` 的路径都必须喂索引**，并且在 `updateMu` 里完成“读 → 合并 → 写 → 喂”。
- 写入是异步的，**不要假设写完立即能搜到**。

---

## 7. 编排机用到谁

| 被调用方 | 用法 |
|---|---|
| 描述机 | executor 里 Analyze / MergeResults；describe 里 LLMStore |
| 索引机 | 唯一实例，Sink（喂食）+ IndexSource（查询、重建、目录） |
| 管理机 | 写盘、取件、维护、启动恢复；编排机给它注入 updateMu 和索引转发器 |
| 混沌机 | `internal/tools/chaos` 遍历注册表生成工具；`internal/mcp` 用 `mabel` 做 Prompts / Resources |
| PostgreSQL | 经 `internal/repo` |

---

## 8. 变更规则

- 新增 MCP 工具 → `internal/tools/<名字>/` + `tools/all` 注册，更新 `MCP服务规范.md`。
- 新增 HTTP 路由 → `router.go`，选好鉴权档位。
- 改表结构 → `init.sql` 和 `schema.go` 迁移**一起改**。
- 新增写 `file_metadata` 的路径 → 必须经 `updateMu` 并喂索引。

---

## 9. 已知疑点（待在 feature-orchestrator 上处理）

以下是写契约时从代码中发现的问题，**本文只记录，没有改代码**。

1. **队列丢事件后要等很久才补。** 队列满或进程崩溃，事件就没了，只能等管理机 T2 巡检发现 mtime / checksum 变化才补描述和索引。
2. **重分析流程有两份**（和管理机契约第 9 节第 2 条是同一个问题）：`executor.go` 和 `manager-go/updater.go`。
3. **单写者靠约定。** “写 `file_metadata` 必须在 `updateMu` 里并喂索引”只写在注释里，没有任何机制强制；新写一条路径很容易漏。
4. **表结构分两处。** `database/init.sql` 建表，但 `file_metadata` 的 `visibility`、`group_id`、`moved_from`、`missing_rounds` 四列只出现在 `internal/repo/schema.go` 里。只看 `init.sql` 看不全实际表结构。
5. **写回前没检查 attributes 能不能解析。** `core/executor.go:96` 和 `core/describe.go:55` 用 `AttrsFromJSON` 读旧字段，
   库里 JSON 损坏时得到空 map，合并后写回会**覆盖掉原有的 `llm-*` 等字段**。应改用描述机新增的 `ParseAttrs`，报错就中止这次写回。
   详见 [`describer.md`](describer.md) 第 9.2 节。当前优先级低：llm 轨还没接入 AI 交互，库里暂无 `llm-*` 数据；接入前必须改完。
6. **仓库里提交了编译产物。** `mcp-server-go/mcp-server-linux` 是已编译的二进制，被 git 跟踪。它会和源码不同步，也会让仓库变大，建议移出版本控制、加进 `.gitignore`。
