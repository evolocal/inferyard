---
name: multi-platform-e2e
description: "Orchestrate real-machine cross-platform multi-node E2E testing across macOS, Windows, and Linux (Studio Hub + remote InferYard nodes). Use when running or adding real-hardware cross-OS pairing, remote engine/model download, remote service, remote benchmark, or report sync E2E verification."
---

# Multi-Platform Real-Machine E2E Playbook

用于组织 **macOS / Windows / Linux** 真机多端联调与端到端回归测试（正式构建 `InferYard Studio` 作为控制端 Hub，配合真实远端节点执行完整业务链路）。

## 核心原则

- **零污染隔离**：控制端使用独立临时 `HOME` 与工作区，绝不读写宿主 `~/.inferyard`；远端节点使用独立测试根目录（如 Windows `%TEMP%\inferyard-e2e\` 或自定义隔离目录、Linux/macOS `/tmp/inferyard-e2e/`）与独立测试二进制目录，严禁覆盖全局 `inferyard` / `inferyardd` 安装。
- **正式构建验证**：真机 E2E 必须驱动正式包（禁用 `--debug-ui`），确保覆盖真实网络、真实下载、真实进程绑定与真实报告渲染。
- **单轮最小代价**：优先使用自训最小模型（如 `EvoLocal/inferyard-tiny-qwen3-GGUF` 的 `inferyard-tiny-qwen3-q4km.gguf`，25.66 MB，ModelScope 主源 + HF 兜底）与单题集（`zh-svg-pelican`），一轮完整联调控制在 3–5 分钟内。
- **真机发现即沉淀回归**：每修一个真机阻塞项，必须补齐对应单测/集成测试，并避免为低概率假设堆砌防御代码。

---

## 联调架构与信号协议

```text
控制端 (Studio Hub, 如 macOS 正式包 + XCUITest)
   │  stdout: E2E_SIGNAL:<stage>:<json>
   │  coord_dir: 沙盒可写临时目录 (如 step4_benchmark_ready.json)
   ▼
协调端 (本地会话 / 编排脚本) ── 远端通道 (SSH / 远端代理 / 文件传输) ──▶ 远端节点 (Windows / Linux / macOS)
```

- **发包方式**：本地在仓库根目录按目标平台交叉编译纯 Go 二进制（`CGO_ENABLED=0 GOOS=<os> GOARCH=<arch> mise exec -- go build -o /tmp/inferyardd ./studio/cmd/inferyardd` 与 `./cmd/inferyard`），传输到远端节点的隔离测试目录直接执行，无需 Python 虚拟环境。
- **状态同步**：UI 测试进程通过 `E2E_SIGNAL:<stage>:<json>` 输出阶段事件（如 `step1_pairing`、`step3_service_running`、`step4_benchmark_done`）；需要远端配合后再继续的步骤，通过 `coord_dir` 内的约定 JSON 文件（如 `step4_benchmark_ready.json`）握手，避免硬编码 `sleep`。
- **异步调度**：后台运行 UI 测试时，持续监测 `xcodebuild.log` 推进阶段；将「清理残留进程 + 零 IP 加入」合并到同一次远端执行，减少往返握手开销。

---

## 标准 6 阶段验证清单

| 阶段 | 验证目标 | 关键断言 |
| --- | --- | --- |
| **1. 前置与清理** | 端口与进程干净 | 控制端 `48860`（TCP/UDP）空闲；远端无残留测试 `inferyard` / `llama-server` 进程；新建当轮独立 `--state-dir` |
| **2. 零 IP 配对** | 局域网自动发现与批准 | 远端执行 `inferyardd node join <code> --state-dir <dir> --no-autostart`（**不传 `--hub`**）与 `inferyardd node connect --state-dir <dir>`；Studio 弹窗批准后节点上线 |
| **3. 远端模型库** | i18n、引擎与模型下载 | 页面无原始 i18n key 泄露；一键安装目标平台引擎与最小测试模型 |
| **4. 远端服务** | 启动、观测与健康状态 | 传入引擎目录或扫描二进制路径启动服务；状态变为 `运行中`；`/v1/models`、`/props`、`/metrics` 均返回 HTTP `200`；CUDA 包保留 `-ngl 999`，CPU 包为 `-ngl 0` |
| **5. 远端测评与报告** | 绑定、执行与同步查看 | 远端对真实服务 PID 完成 `config create` + `config bind`；Studio 发起 `zh-svg-pelican` 测评至终态（失败时立即退出）；同步报告并断言 `导入自 <节点>` + `已从原始证据核验`，打开报告详情确认耗时/吞吐/内存指标渲染 |
| **6. 清理与视觉核验** | 停止服务与截图复核 | Studio 一键停止远端服务（状态变为 `已停止`）；停止远端测试 agent；导出 `Results.xcresult` 截图并人工/视觉抽查关键帧 |

---

## 平台专属避坑清单

### Windows 节点
- **文件锁（`os error 32`）**：覆盖替换远端测试目录里的 `inferyard.exe` / `inferyardd.exe` 前，必须先停止该隔离目录中运行的 `inferyard.exe`、`inferyardd.exe` 与 `llama-server.exe`。
- **避免残留自启动项**：联调执行 `inferyardd node join` 时务必附加 `--no-autostart`，防止写入当前用户的 `InferYardAgent` Windows 登录自启动项。
- **虚拟网卡与代理**：宿主机存在 VPN/虚拟网卡（如 `tun0` / `wintun` 等）时，零 IP UDP 发现需依赖按局域网 IPv4 网卡并行绑定；若存在 `HTTP_PROXY`，排查本机 `127.0.0.1` 探测时需区分 `trust_env=True/False`。
- **路径输入**：在 macOS XCUITest 中向输入框填写 Windows 反斜杠路径（如 `C:\...`）时，使用剪贴板 `NSPasteboard` + `Cmd+A` / `Cmd+V`，不要用 `typeText`。

### macOS 控制端 / 节点
- **端口残留**：每次运行前执行 `lsof -nP -iTCP:48860 -iUDP:48860`；残留旧 Studio 进程会导致 Hub 回退随机端口，使零 IP UDP 发现失效。
- **XCUITest 沙盒**：`PreviewUITests-Runner` 无法向 `studio/build/` 写文件，协调文件必须放在 `FileManager.default.temporaryDirectory`。
- **可访问性匹配**：MyGo `outlineIconButton(...).Label(...)` 在 macOS AX 树中暴露为 `title` 而非 `label`；匹配按钮时使用 `title CONTAINS ... OR label CONTAINS ...`。
- **状态文案**：`MYGO_LOCALE=zh-Hans` 下，远端任务完成态（`common.state.done`）显示为 `已结束`，测试脚本需同时兼容 `已结束` / `已完成` 并在出现 `失败` 时立即失败退出。

### Linux 节点
- **后端与 GPU 观测**：分别验证 NVIDIA（`nvidia-smi` → `cuda`）、AMD（ROCm → `hip`）与纯 CPU（`cpu`）的 `engine.backend` 推断与 `-ngl` 一致性。
- **服务权限与自启动**：同样使用 `--no-autostart` 避免修改用户 systemd unit；确认 `llama-server` 与 `inferyard` / `inferyardd` 同用户运行以满足进程属主与回环连接校验。
- **无头环境**：Linux 若作为纯远端节点，只需 `inferyardd node join`/`connect` 独立纯 Go 二进制；若后续作为 Studio 控制端，需准备独立 X11/Wayland 会话与桌面自动化驱动。

---

## 审查与交付衔接

- 联调暴露的问题在独立分支修复并补齐单测后，合入前先检查 `origin/main` 是否有并行合并的同类改动，避免重复代码。
- 提交 PR 后完成独立代码审查与 CI 验证，确认全部阻塞项清零后再决定是否合并。
