# Manager Contract（manager-go）

> 本文是管理机（manager-go）的**契约**：调用方可以依赖什么、必须遵守什么。
> 记录的是代码**当前实际行为**（基于 dev `38113e5`），不是设计愿景。
>
> - 模块概览、域清单 → 见 [`管理机.md`](../管理机.md)、`manager-go/README.md`。
> - 更新与索引协作 → 见 [`管理机与索引机更新机制.md`](../管理机与索引机更新机制.md)。
> - **改契约的顺序：先改本文 → 再改代码 → 再改调用方。**

---

## 1. 职责

文件**位置与谱系**的唯一知情者：文件存在盘上哪里、逻辑路径是什么、从哪复制/移动来的，只有管理机知道。
其他机器只拿 uuid 或逻辑路径来问它。

管理机的数据在三个地方：

| 阶段 | 位置 | 形态 |
|---|---|---|
| 文件本体 | `dataDir/<uuid前2位>/<uuid><扩展名>` | 随机文件名，盘上看不出逻辑结构 |
| 元数据 | PostgreSQL `file_metadata` 表（`database/init.sql:96`），经 `Store` 接口读写 | 一个文件一行：`uuid`、`file_path`（逻辑路径，唯一键）、`checksum`、`size_bytes`、`is_deleted`、`copied_from`、`attributes` 等 |
| 内存 | 取件缓存（`buffer.go`，LRU 64MB，单条目上限 = `describer.MaxFullBytes`） | 可丢，只加速 agent 反复读 |

**形态**：Go 库 `github.com/Reisentyann/Mabel-s-Tentacles/manager-go`，单包。
**不写 SQL**：表结构和 SQL 都在编排机的 `internal/repo`（`manager_adapter.go` 实现 `Store`）。
依赖 `describer-go`（重分析）和 `common`（路径校验、checksum）。

---

## 2. 快速开始

管理机需要数据库才能跑，真实装配在 `mcp-server-go/cmd/server/main.go`，顺序是：

```
mgr := manager.New(store, dataDir, sink, extMime, downloadConfig)
orch.BindManager(mgr)              // 接上编排机的 updateMu（单写者）
mgr.RecoverPendingMoveOps(ctx)     // 启动恢复：先移动
mgr.RecoverPendingIntakes(ctx)     //          再入库
// 之后才接收请求
```

---

## 3. 结构

```
manager-go/
├── manager.go      门面 Manager、New、IndexSink
├── store.go        Store 接口、MetaRow / MetaRecord
├── intake.go       新文件入库：Write / WriteReader / ImportFile / CopyByLogic
├── modify.go       追加 / 覆盖
├── move.go         改逻辑路径（必要时改物理文件名）
├── placement.go    uuid → 物理路径
├── fetch.go        取件：Locate / Open / Read
├── buffer.go       取件缓存
├── download.go     签名下载链接
├── updater.go      重分析（T2 巡检 / T3 单文件）
├── audit.go        盘与库对账，只报告
├── cleanup.go      清理计划 + 执行
├── directories*.go 目录、导入导出
├── tree.go / lineage.go  逻辑树、谱系
└── *_recovery.go   崩溃恢复
```

---

## 4. 数据流向

### 4.1 写入新文件

```
ReserveMeta 占位（生成 uuid）
    ──► 写 .partial + Sync
    ──► 硬链接发布到正式路径
    ──► CompleteIntake 确认
```

- 发布前失败 → 归档占位，释放逻辑路径。
- 发布后、确认前崩溃 → 留在 pending，下次启动 `RecoverPendingIntakes` 收尾。
- 同一个逻辑路径（含软删和占位中的）**拒绝重复写入**，返回 `ErrKeyExists`。
- 大文件走 `WriteReader` / `ImportFile` 流式落盘，**文件本体没有大小上限**。

### 4.2 修改与移动

- `Modify`：追加或覆盖，原子替换文件。
- `Move`：改逻辑路径并记录谱系（`moved_from`），同一事务；改了扩展名才会改物理文件名，并先写恢复记录。
- **只负责改文件**。修改后的重分析、刷索引由编排机的维护门面做；直接调 `Manager.Modify` 不会触发重分析。

### 4.3 取件

```
uuid / 逻辑路径 ──► Locate（只报位置，软删也报）
                └─► Open / Read（拿内容，软删 / 幽灵 拒绝）──► 先查缓存，再读盘
```

### 4.4 重分析（updater）

```
巡检 T2（Backfill）/ 单文件 T3（AnalyzeFile）
    ──► IsStale 判断要不要重跑
    ──► describer.Analyze ──► 临界区内：GetMeta → MergeResults → UpsertMeta → sink.Update
```

- 盘上连续 3 轮找不到的文件，自动软删（“幽灵”）。
- 读旧 attributes 目前用 `describer.AttrsFromJSON`（`updater.go:220`），JSON 损坏时会当成空 map 合并写回，见第 9 节第 5 条。
- 临界区由编排机经 `SetMetaUpdateRunner` 注入，和编排机自己的写路径共用同一把锁。

### 4.5 下载

`IssueDownloadURL` 生成带过期时间的签名链接；`VerifyDownloadTicket` 验签。无状态，不存库。`Secret` 为空时下载功能关闭。

---

## 5. 错误

用 `errors.Is` 判断：

| 错误 | 含义 |
|---|---|
| `ErrNotFound` | 没有这个文件 |
| `ErrDeleted` | 已软删 |
| `ErrGhost` | 库里有、盘上没了 |
| `ErrPending` | 还在入库或移动中 |
| `ErrInvalidPath` | 逻辑路径不合法（含穿越） |
| `ErrKeyExists` | 逻辑路径已被占用 |
| `ErrDirectoryExists` | 目录已存在 |

---

## 6. 调用方必须遵守

- **启动时先 `RecoverPendingMoveOps`，再 `RecoverPendingIntakes`，然后才接请求。**
- **全进程只有一个 Manager**，构造后不能复制。
- **修改、移动要走编排机的门面**（`ModifyFile` / `MoveFile`），否则不会重分析、不会刷索引。
- 自动流程（巡检、对账）**只报告不动手**；清理必须显式调 `PlanCleanup` → `ApplyCleanup`。
- 归档根（如 `旧内容/`）和数据根不能互相包含。

---

## 7. 谁在用管理机

| 调用方 | 用到 | 场景 |
|---|---|---|
| `mcp-server-go/cmd/server/main.go` | New、Recover* | 装配、启动恢复 |
| 编排机 `core/maintenance.go` | Modify、Move、AnalyzeFile、Backfill | 维护门面 |
| 编排机 `core/search.go` | LocateMany | 检索后凭 uuid 取件 |
| MCP 工具 `internal/tools/*` | Write、Read、Move、目录类、ImportFile | 文件操作工具 |
| HTTP `internal/api/*` | 上传、下载、目录导入导出、审计 | 管理台 |
| 混沌机装配 `internal/tools/chaos` | ImportFile | `jm_comic` 下载入库 |

管理机依赖的 `Store` 由 `internal/repo/manager_adapter.go` 实现。

---

## 8. 变更规则

- 改 `Store` 接口 → 同步改 `internal/repo/manager_adapter.go`。
- 改物理布局（`placement.go`）→ 必须写迁移，否则已有文件全部找不到。
- 新增会改文件的方法 → 想清楚崩溃时怎么恢复，并接进编排机维护门面。
- 改导出方法签名 → 先改本文，再改第 7 节调用方。

---

## 9. 已知疑点

### 9.1 已在 feature-manager 修复（2026-12-10）

| 原疑点 | 现在的行为 |
|---|---|
| `IndexSink` 注释写“为兼容保留”，实际是 T2/T3 喂索引的唯一在用通道，照注释删掉会让回填后索引不更新 | 注释改为说明真实职责：经编排机 `ManagerIndexSinkBound()` 在 `updateMu` 内按 uuid 重读 DB 快照再喂索引 |
| T2/T3 的分析在锁外，期间若 T1 / 修改已写入新内容，T2 进锁后会用旧结果和旧 checksum 覆盖新值（下一轮才自愈） | 锁内复核 checksum：库里的值既不是分析开始时读到的、也不是本次算出的，就返回 `ErrSuperseded` 放弃写回。Backfill 记 INFO 跳过；T3 `AnalyzeFile` 把错误返回调用方 |

### 9.2 仍未处理

1. （原“`IndexSink` 名存实亡”已修复，见 9.1。）
2. **重分析流程和编排机重复。** `updater.go` 和编排机 `executor.go` 各写一遍“读盘 → checksum → Analyze → 读旧 → Merge → Upsert → 喂索引”，改一边容易漏另一边。
3. **绕过门面的修改不会重分析。** 直接调 `Manager.Modify` 能改文件，但描述和索引不会更新，只能等 T2 巡检靠 checksum 发现。接口上没有任何提示。
4. **`init.sql` 不是完整表结构。** `MetaRow` 用到的 `missing_rounds`、`moved_from` 在 `init.sql` 里没有，只在 `internal/repo/schema.go` 的列清单里（另外还有 `visibility`、`group_id`）。只看 `init.sql` 会以为这些列不存在。
5. **写回前没检查 attributes 能不能解析。** `updater.go:220` 用 `AttrsFromJSON` 读旧字段，库里 JSON 损坏时得到空 map，
   合并后写回会**覆盖掉原有的 `llm-*` 等字段**。描述机已提供 `ParseAttrs`（返回 error），这里应改用它，报错就跳过这个文件并记日志。
   详见 [`describer.md`](describer.md) 第 9.2 节。当前优先级低：llm 轨还没接入 AI 交互，库里暂无 `llm-*` 数据；接入前必须改完。
