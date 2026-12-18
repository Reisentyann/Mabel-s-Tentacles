# Chaos Contract（chaos-go）

> 本文是混沌机（chaos-go）的**契约**：调用方可以依赖什么、必须遵守什么。
> 记录的是代码**当前实际行为**（基于 dev `38113e5`），不是设计愿景。
>
> - 模块概览、各组件说明、新增组件步骤 → 见 [`混沌机.md`](../模块/混沌机.md)。
> - **改契约的顺序：先改本文 → 再改代码 → 再改调用方。**

---

## 1. 职责

**和文件无关的娱乐功能集合**：梅贝尔台词、伪随机、真随机、JMComic 查询下载。
每个功能是一个自注册的 `Feature`，编排机遍历注册表，自动为每个功能生成一个同名 MCP 工具。

混沌机的数据在这些地方：

| 内容 | 位置 |
|---|---|
| 梅贝尔台词 | `mabel/lines.txt`（编译进二进制） |
| 随机源 | 进程内 `Chaos` 实例（`Default()` 单例） |
| 真随机 | 外部 HTTP 接口（见 4.3），不落盘 |
| JMComic 下载产物 | 子进程写到本地路径，**由编排机交给管理机 `ImportFile` 入库**，混沌机自己不入库 |

**形态**：Go 库 `github.com/Reisentyann/Mabel-s-Tentacles/chaos-go`，**零 Go 依赖**，不碰数据库，不 import 任何兄弟模块。

---

## 2. 快速开始

```powershell
Set-Location chaos-go
go run ./cmd/chaos                          # 默认 mabel_quote，随机 1-5 段台词
go run ./cmd/chaos mabel_quote count=2
go run ./cmd/chaos pseudo_random
go run ./cmd/chaos -source lfdr true_random count=16   # 会访问外网
```

在代码里调用：

```go
import (
    "github.com/Reisentyann/Mabel-s-Tentacles/chaos-go"
    _ "github.com/Reisentyann/Mabel-s-Tentacles/chaos-go/all" // 必须：注册全部功能
)

out, err := chaos.Run("mabel_quote", chaos.Params{"count": 2})
```

---

## 3. 结构

```
chaos-go/
├── chaos.go       Chaos 实例：并发安全的随机源 + 可选真随机熵源
├── feature.go     Feature 接口、注册表、Run、参数读取助手
├── all/           一行 import 注册全部功能
├── mabel/         mabel_quote：梅贝尔台词
├── pseudorandom/  pseudo_random：伪随机
├── truerandom/    true_random：真随机（ANU / 济南 / LFDR 三个量子源）
├── jmcomic/       jm_comic：调 Python 的 JMComic 查询与下载
└── cmd/chaos/     命令行
```

---

## 4. 数据流向

### 4.1 一次功能调用

```
agent 调 MCP 工具（工具名 = Feature.Name）
    ──► internal/tools/chaos 把参数转成 Params
    ──► Chaos.Run(name, params) ──► Feature.Run ──► map 结果体 ──► 原样返回 agent
```

参数按 `Feature.Params()` 声明自动生成工具 schema；读参数用 `IntParam` / `StrParam` / `BoolParam`，缺失或坏值取默认值。

### 4.2 jm_comic 的文件产出

```
Feature.Run ──► 子进程跑 Python（PYTHONUTF8=1）──► 下载到本地归档路径
    ──► stdout 里 ##JMRESULT## 开头的行是结果 JSON
    ──► 编排机特殊钩子：manager.ImportFile 入库 + 写描述
```

**这是唯一一个产生文件的功能**，入库逻辑在编排机 `internal/tools/chaos/chaos.go`，不在混沌机里。

### 4.3 真随机

```
装配层 SetEntropySource(ANU / Jinan / LFDR) ──► true_random 调 Bytes(n)
```

| 源 | 名称 | 接口 |
|---|---|---|
| ANU | `quantum:au-anu` | `https://qrng.anu.edu.au/API/jsonI.php` |
| 济南 | `quantum:cn-jinan` | `https://www.randomnessbeacon.com/index/random/find` |
| LFDR | `quantum:de-lfdr` | `https://lfdr.de/qrng_api/qrng` |

- **不回退**：取数失败就报错，绝不拿伪随机冒充。
- 没注入熵源时返回 `ErrNoEntropy`。目前服务端**默认不注入**（休眠）。

---

## 5. 功能一览

| 功能名 | 做什么 | 会访问外部 |
|---|---|---|
| `mabel_quote` | 随机梅贝尔台词 | 否 |
| `pseudo_random` | 伪随机数 / 抽取 | 否 |
| `true_random` | 量子真随机（默认休眠） | 是，外网 HTTP |
| `jm_comic` | JMComic 查询与下载 | 是，Python 子进程 + 外网 |

---

## 6. 调用方必须遵守

- **必须 import `chaos-go/all`**，否则注册表为空。
- 功能名唯一；空名或重名在 `init()` 时直接 panic。
- `Register` 只在 `init()` 里调。
- 结果体原样返回 agent，功能里不要放不想让 agent 看到的东西。
- `jm_comic` 依赖本机装好 Python 和 JMComic-Crawler-Python；没装时调用会报错。

---

## 7. 谁在用混沌机

| 调用方 | 用到 | 场景 |
|---|---|---|
| 编排机 `internal/tools/chaos` | Features、Run | 自动生成 MCP 工具；jm_comic 入库钩子 |
| 编排机 `internal/mcp/prompts.go`、`resources.go` | `mabel` | MCP Prompts / Resources 里的台词 |
| `cmd/chaos` | Run、SetEntropySource | 命令行 |

---

## 8. 变更规则

- 新增功能 → 建子目录实现 `Feature`，`init()` 里 `Register`，`all/all.go` 加一行 import。装配层不用改。
- 改功能名 → 等于改 MCP 工具名，agent 那边会找不到旧工具。
- 改 `Feature` 接口 → 同步改 `internal/tools/chaos`。

---

## 9. 已知疑点（待在 feature-chaos 上处理）

以下是写契约时从代码中发现的问题，**本文只记录，没有改代码**。

1. **jm_comic 破坏了“和文件无关”。** 定位写的是与文件无关，但 `jm_comic` 会下载文件，编排机里专门为它写了 `if f.Name() == "jm_comic"` 的特殊分支。以后再有产生文件的功能，就得继续加特例。可以考虑在 `Feature` 上加一个“产出文件”的可选接口。
2. **jm_comic 依赖外部 Python 环境**，Go 测试和 Docker 镜像是否都带上了 Python，待核实。
