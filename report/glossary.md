# InferYard 中英对照术语表 (Bilingual Glossary)

本表是全仓库（`studio/` 多语言界面、`cli/` 输出与文档、`benchmarks/`、根级 `README` 及 `report/` 测评报告）统一的**中英文标准术语真相源**。

- 新增或修改 Studio `l10n`（`en.json` / `zh-Hans.json`）、CLI 文案、项目文档与测评报告时，严格采用本表标准译名，禁止自造同义词或使用口语黑话。
- `report/` 下的各篇测评报告直接引用本表术语，不在报告正文内重复展开概念解释。
- **符号与单位规范**：上下文千位后缀统一用大写 `K`（如 `8K / 32K / 64K / 128K / 200K / 256K`）；中文正文使用单数 `token`（不写复数 `tokens`）；实测内存与文件体积统一用二进制 `GiB`（不写 `G`），仅硬件厂商标称规格使用十进制 `GB`。

---

## 一、测评体系、题集与工作流 (Benchmarks, Task Sets & Workflows)

| 中文标准术语 | English Standard Term | 定义与口径说明 |
| :--- | :--- | :--- |
| **测评** | **Benchmark** | 对本地模型服务执行确定性题集通过率、速度或资源测量的统称（全仓统一用“测评”，不混用“评测”或“基准测试”）。 |
| **常规测评** | **Standard Benchmark** | 按固定测评题集执行的常规题集与性能测评（默认运行 `zh-core` 作为中文指令可靠性代理指标，可选附加 `zh-svg-pelican`、`zh-os-ops`、`zh-vision` 等题集）。 |
| **测评题集** | **Task Set** | 人工审核并冻结的测试题目集合；任何新增题集都必须在 `predicts_workload` 中说明它预测哪个真实工作负载，不得以笼统的“模型质量”概括（仅 CLI 命令、文件名与 Schema 字段名保留 `bundle`；不称“题库”“题包”“套题”）。 |
| **测评配置** | **Benchmark Config** | 声明目标引擎、模型、启动参数与生成条件的配置文件（`config.toml`）。 |
| **Agent 交互** | **Agent Interaction** | 在 `128K / 200K / 256K` 长上下文档位驱动真实本地编码 Agent CLI（`dima` / `codex`）经观测代理完成多轮工具调用、测量冷启动预填充、热轮次 TTFT、KV 缓存命中率、前缀稳定性与任务通过率的测评模式，预测真实长上下文编码 Agent 排障工作负载（套件标识 `agent-interaction`；界面不简称“专项”或“专项测评”）。 |
| **调优** | **Tune** | Studio 中自动对比多套候选组合或启动参数并推荐最优配置的模式，包含 **选组合**（**Pick Combo**）与 **调参数**（**Tune Parameters**）两种方式；运行历史归属徽章称 **优选批次**（**Config Batch**），结果状态含 **速度下限**（**Speed Floor**）、**低于下限**（**Below Floor**）、**第一轮晋级**（**Promoted**）、**未参与排名**（**Unranked**）与 **硬件已变化**（**Hardware Changed**）。 |
| **矩阵测评** | **Matrix Run** | CLI 无人值守批量执行「引擎 × 模型 × 上下文长度 × 启动参数变体」的自动化命令（`inferyard matrix run`），与 Studio 的 **调优** 定位对应。 |
| **`zh-core`**（**中文指令可靠性**） | **`zh-core`** (**Chinese Instruction Reliability**) | 内置 120 题**中文指令可靠性代理指标**题集（不作为笼统的“模型质量”总评），用于预测日常中文指令执行、结构化信息抽取、受限问答与 Schema 约束 JSON 流水线等依赖严格遵循约束的工作负载，含以下 6 个固定类别（每类 20 题）：<br>• **指令遵循** ↔ **Instruction Following** (`instruction`)<br>• **信息提取** ↔ **Information Extraction** (`extraction`)<br>• **知识问答** ↔ **Grounded Q&A** (`qa`)<br>• **数学计算** ↔ **Math & Logic** (`math`)<br>• **文本分类** ↔ **Text Classification** (`classification`)<br>• **结构化输出** ↔ **Structured Output** (`structured`) |
| **`zh-core` 得分** | **`zh-core` Score** | `zh-core` 120 道题中回答通过的题数与通过率（如 `98/120 (81.7%)`），反映中文指令可靠性代理表现，而非笼统的模型质量（通用比率称 **通过率** / **Pass Rate**，不混用 `zh-core accuracy`）。 |
| **六类分项得分** | **Category Breakdown** | 按“指令遵循 / 信息提取 / 知识问答 / 数学计算 / 文本分类 / 结构化输出”顺序排列的单类通过题数（每项满分 `20`）。 |
| **`zh-os-ops`**（**跨平台系统操作**） | **`zh-os-ops`** (**Cross-OS Operations**) | 内置 30 道跨平台虚拟系统多轮工具调用题集，预测本地 DevOps 与运维 Agent 在 Windows / Linux / macOS 终端中的多轮排障、配置修复与防误删红线防御表现。 |
| **`zh-vision`**（**中文视觉与多模态**） | **`zh-vision`** (**Chinese Vision**) | 内置 30 道中文视觉多模态题集（34 张图），预测本地多模态助手处理中文文档 OCR、图表读数、表格版面结构解析、空间定位与开发截图多图对比的表现。 |
| **`zh-svg-pelican`**（**SVG 鹈鹕骑车**） | **`zh-svg-pelican`** (**SVG Pelican**) | 内置 1 道动画 SVG 绘图展示题集，原始证据保留生成内容并在 Studio 渲染预览，不计分（仅作一次性 SVG 视觉直出定性预览，不作为定量工作负载预测指标）。 |
| **`zh-smoke`**（**快速检查**） | **`zh-smoke`** (**Quick Check**) | 内置 24 道轻量快筛题集（覆盖全部 6 个类别，每类 4 题），仅预测基础推理链路、模板与评分器是否通畅，不能外推为生产工作负载能力（对外不使用 QA 黑话“冒烟测试 / Smoke”）。 |
| **续测** | **Resume** | 从中断或未完成的测评记录继续执行剩余题目或配置（不混用“续跑”“断点续跑”）。 |
| **测评报告** / **原始证据** | **Benchmark Report** / **Raw Evidence** | 原始证据指落盘封存的逐题输入输出、计时与资源采样；测评报告指由原始证据离线核验后生成的 `studio.json` 报告。 |
| **工作区** / **设备检查** | **Workspace** / **Device Check** | 存放结果、模型、引擎与报告的统一根目录；启动前的只读硬件与环境检查在界面统一称 **设备检查**（不向用户暴露 `Preflight` / “预检”）。 |
| **受管** / **已关联** | **Managed** / **Linked** | **受管**：由 Studio 或 CLI 下载、安装并管理生命周期的引擎/模型/服务；**已关联**：用户自行安装并手动注册路径的外部资产。 |

---

## 二、速度、吞吐与耗时指标 (Speed, Throughput & Latency Metrics)

| 中文标准术语 | English Standard Term | 定义与口径说明 |
| :--- | :--- | :--- |
| **`token`** | **`token`** | 模型分词与计速的基本单位（1 个 `token` 约合 0.6–0.8 个汉字或 0.75 个英文单词；中文统一用单数 `token`，API 密钥请称 **凭据**，设计变量称 **动效参数 / 颜色变量**，不与 `token` 撞词）。 |
| **`tok/s`** | **`tok/s`** | 界面、文档与报告统一使用的速率单位（每秒 `token` 数；仅 CLI 底层观测 Schema 枚举保留 `token/s`，正文不写 `tokens/s` 或 `t/s`）。 |
| **预填充速度** *(表头简称：**预填充**)* | **Prefill Speed** *(short: **Prefill**)* | 模型读取并处理输入提示词的速率（单位：`tok/s`）。 |
| **冷启动 TTFT** / **输入耗时** | **Cold TTFT** / **Input Time** | 长上下文首轮请求中，模型处理完整初始提示词所消耗的时间（单位：`s`）。 |
| **首字延迟** | **Time to First Token (`TTFT`)** | 从发出请求到收到模型首个输出 `token` 的等待时间（单位：`s` 或 `ms`；CLI 流式分块指标细分为 **首内容延迟** `First Content Latency`、**首答案延迟** `First Answer Latency` 与 **首正文延迟** `First Body Text Latency`）。 |
| **解码速度** *(表头简称：**解码**)* | **Decode Speed** *(short: **Decode**)* | 扣除预填充与网络往返耗时后，引擎连续生成文本的逐题中位数速率（单位：`tok/s`，对应 CLI 底层指标 `L07`）。 |
| **输出吞吐** | **Output Throughput** | 客户端侧从发出请求到接收完毕的端到端输出速率（包含预填充与请求转发耗时，单位：`tok/s`；CLI 底层细分逐请求 `L04` 与整批合计 `N04`）。 |
| **请求耗时** | **Request Latency** | 完成单次请求的端到端耗时，汇总统计使用 **中位请求耗时**（**Median Request Latency**, `p50`）与 **P95 请求耗时**（**P95 Request Latency**, `p95`）；网络连接探测往返时间称 **延迟**（**Latency**）。 |
| **完成请求/秒** / **达标请求/秒** | **Completed req/s** / **Goodput req/s** | 单位时间内协议完整完成的请求数（`N01`）及同时满足质量与耗时阈值的达标请求数（`N02`）。 |
| **输出内容块到达间隔** | **Output Chunk Arrival Intervals** | 流式响应中相邻非空内容块的客户端到达间隔（单位：`ms`，对应 `L05`）。 |

---

## 三、显存、内存与运行方式 (Memory & Execution Modes)

| 中文标准术语 | English Standard Term | 定义与口径说明 |
| :--- | :--- | :--- |
| **专用显存** *(简称：**显存**)* | **Dedicated VRAM** *(short: **VRAM**)* | 独立显卡板载物理显存占用量（单进程显卡占用称 **服务显存** / **Service VRAM**）。 |
| **共享显存** | **Shared GPU Memory** | 独立显存不足时操作系统显卡驱动自动借用的系统内存；集成显卡无独立显存时称 **共享系统内存**（**Shared System Memory**）。 |
| **统一内存** | **Unified Memory** | Apple Silicon 架构下 CPU 与 GPU 直接共享的物理内存。 |
| **进程内存** | **Process Memory** | 单个推理服务进程占用的常驻物理内存（服务监控称 **服务进程内存** / **Service Process Memory**；macOS 下内核管理的 Metal 缓冲区不完全计入此项）。 |
| **系统内存** | **System Memory** | 电脑物理内存（RAM）。运行期全系统已用物理内存最高值称 **峰值系统内存**（**Peak System Memory**）；单服务采样最高值称 **峰值内存**（**Peak Memory**）。 |
| **可用内存** | **Available Memory** | 当前系统可分配给新任务使用的物理内存余量（不简称“可用余量”）。 |
| **全显存运行** | **Full VRAM** | 模型权重与 KV 缓存全部装入独立显卡专用显存运行，不借用系统内存计算。 |
| **CPU+GPU 混合运行** | **CPU+GPU Hybrid** | 模型体积超出专用显存容量时，部分层放入显卡显存、其余层放入系统内存由 CPU 与 GPU 协同计算（不称“混合卸载”）。 |
| **SSD 按需加载** | **SSD On-Demand Streaming** | 模型体积接近或超过物理内存容量时，常驻层留驻内存、其余专家权重从固态硬盘动态流式读取。 |
| **显存偏紧** / **内存不足** | **Tight VRAM** / **Insufficient Memory** | 硬件适配评级中，模型接近显存上限或超出当前可用内存容量的状态标签。 |

---

## 四、模型架构、格式与量化精度 (Model Architectures, Formats & Quantization)

| 中文标准术语 | English Standard Term | 定义与口径说明 |
| :--- | :--- | :--- |
| **全参数模型** | **Dense Model** | 每生成 1 个 `token` 均调用全部参数的常规模型架构（不称“稠密模型”）。 |
| **混合专家模型 (`MoE`)** | **Mixture-of-Experts Model (`MoE`)** | 总参数量大、但每次生成仅激活部分专家子模块的架构（如 `35B-A3B` 表示总参数 35B、单次激活 3B）。 |
| **传统注意力模型** | **Full-Attention Model** | 全部层采用标准注意力机制，KV 缓存随输入长度线性增长的模型（如 `Qwen3-8B`）。 |
| **混合注意力模型** | **Hybrid-Attention Model** | 结合线性注意力/状态空间层与标准注意力，大幅降低长上下文 KV 缓存占用的架构（如 `Qwen3.5` / `3.6` / `3.8`）。 |
| **思考模式**（**开启** / **关闭**） | **Thinking Mode** (**On** / **Off**) | 控制模型是否在最终答案前输出内部思考过程（对应 CLI `--reasoning-mode {on,off}`；不称“推理模式”，不与表示模型计算的“推理 / Inference”混称）。 |
| **量化精度** | **Quantization Precision** | 模型权重压缩规格，如 8 位（`8bit`、`Q8_0`）、6 位（`6bit`）、4 位（`4bit`、`mxfp4`、`OptiQ-4bit`、`Q4_K_M`、`UD-Q4_K_XL`、`MXFP4-Q8`）及 2–3 位（`3bit`、`IQ3_XXS`、`Q2_0`、`PQ2_0`、`IQ2_XXS`）。 |
| **`GGUF`** (`.gguf`) | **`GGUF`** (`.gguf`) | `llama.cpp` 生态通用的单文件（或多分片）模型格式。 |
| **目录模型** | **Directory Model** | 包含配置文件、分词器与多分片权重（如 MLX 或 Hugging Face Safetensors）的文件夹模型格式。 |
| **Strata 模型包** / **PolyStrata 模型包** | **Strata Pack** / **PolyStrata Pack** | 分别对应官方 `Strata` 与社区 `PolyStrata` 引擎的专用模型包格式（内部共享 `strata_pack` 标识，按 `PackFamily` 严格隔离展示与引擎匹配）。 |
| **NInfer 容器** (`.ninfer`) | **NInfer Container** (`.ninfer`) | `NInfer` 引擎专用的模型容器格式，可同时封装主干权重与 `MTP` 预测头。 |

---

## 五、上下文、KV 缓存与加速机制 (Context, KV Cache & Acceleration)

| 中文标准术语 | English Standard Term | 定义与口径说明 |
| :--- | :--- | :--- |
| **上下文长度** | **Context Length** | 单次会话允许“输入 + 输出”容纳的最大 `token` 数（如 `8K = 8,192`、`32K = 32,768`、`64K = 65,536`；选择档位称 **上下文档位** / **Context Tier**；英文统一用 `context length` 而非 `context size`）。 |
| **KV 缓存** | **KV Cache** | 推理过程中用于保存前文历史键值状态的显存/内存缓存空间（中文不混写 `KV cache`，不省去“缓存”二字）。 |
| **KV 缓存精度** | **KV Cache Precision** | KV 缓存的数据存储精度，常见档位统一小写：`f16`（16 位未压缩）、`q8_0` / `INT8` / `fp8`（8 位压缩，省约一半缓存空间）、`q4_0`（4 位压缩）。 |
| **KV 缓存分层** | **KV Cache Tiering** | 将当前活跃上下文保留在专用显存、将较早历史 KV 缓存分页换出至系统内存的调度机制。 |
| **提示词缓存** | **Prompt Cache** | 服务端缓存历史请求前缀状态以减少重复预填充的机制（中文不混写 `prompt cache`）。 |
| **推测解码** | **Speculative Decoding** | 先由轻量草稿模块预测多个候选 `token`、再由主模型一次性并行校验的通用无损加速机制。 |
| **多词并行预测 (`MTP` / `MTP4`)** | **Multi-Token Prediction (`MTP` / `MTP4`)** | 利用模型原生训练的辅助预测头实现的推测解码（`MTP4` 表示单步最多预测 4 个候选 `token`）。 |
| **预测采纳率** | **Acceptance Rate** | 推测解码或多词并行预测中，候选 `token` 通过校验并被直接采纳的百分比（不简称“接受率”）。 |

---

## 六、参测推理引擎与常用启动参数 (Engines & Launch Flags)

| 中文标准名称 / 参数 | English Standard Name / Flag | 说明 |
| :--- | :--- | :--- |
| **官方 `llama.cpp`** | **Official `llama.cpp`** | `ggml-org` 官方构建版本（目录徽标：**官方原版（ggml-org）** / **Official (ggml-org)**）。 |
| **`llama.cpp`（PrismML 分支）** | **`llama.cpp` (PrismML Fork)** | PrismML 团队维护的衍生分支，额外支持 1–2 位量化算子（目录徽标：**PrismML 分支** / **PrismML Fork**）。 |
| **`mlx-lm`** | **`mlx-lm`** | Apple Silicon 原生 MLX 目录模型推理引擎（全仓统一使用小写 `mlx-lm`，不写 `MLX-LM`）。 |
| **`oMLX`** | **`oMLX`** | Apple Silicon 原生 MLX 推理服务，支持连续批处理、分级前缀缓存与内置 `/admin` Web UI。 |
| **`vLLM`** / **`vllm-metal`** | **`vLLM`** / **`vllm-metal`** | 高吞吐目录模型推理引擎及其 Apple Silicon Metal 后端版本。 |
| **`Strata`** | **`Strata`** | 官方 Strata Terminal 推理引擎（支持 `GGUF` 与 `.strata` 模型包及原生自动调优）。 |
| **`PolyStrata`** | **`PolyStrata`** | 社区多架构 PolyStrata 推理引擎（支持兼容 `GGUF` 与 `PolyStrata 模型包`）。 |
| **`NInfer`** | **`NInfer`** | 随社区 `KVMem` 项目发布的 CUDA 原生推理引擎，支持 `.ninfer` 容器、`MTP`、`INT8` KV 缓存与 `KVMem` 缓存分层。 |
| **`KVMem`** | **`KVMem`** | 社区独立 KV 缓存分层服务（`llama-kvmem-server`）。 |
| `-c <数值>` | `-c <tokens>` | 指定 `llama.cpp` / `PolyStrata` 最大上下文长度。 |
| `-ngl <数值 / auto>` | `-ngl <layers / auto>` | 指定加载至 GPU 的模型层数（**GPU 层数** / **GPU Layers**，不称 `GPU Offload` 或“卸载层数”）。 |
| `-fa on` | `-fa on` | 开启 **Flash Attention**，加速预填充并降低 KV 缓存开销。 |
| `-ctk <精度> -ctv <精度>` | `-ctk <type> -ctv <type>` | 指定 `llama.cpp` / `KVMem` 的 KV 缓存精度（如 `-ctk q8_0 -ctv q8_0`）。 |
| `--no-mmap` | `--no-mmap` | 关闭操作系统文件内存映射（`mmap`），直接读取权重以减少系统内存占用。 |
| `--no-kvmem` / `--no-prefix-reuse` | `--no-kvmem` / `--no-prefix-reuse` | 在 `NInfer` 逐题测评中关闭 KV 缓存分层与跨请求前缀缓存复用。 |
| `--gpu-memory-utilization` / `-tp` | `--gpu-memory-utilization` / `-tp` | `vLLM` 的 **显存占用上限**（**GPU Memory Cap**）与 **张量并行**（**Tensor Parallel**）。 |
| `sudo sysctl iogpu.wired_limit_mb=<MB>` | `sudo sysctl iogpu.wired_limit_mb=<MB>` | 临时调整 macOS 允许 GPU 锁定的统一内存上限（设为 `0` 恢复系统默认）。 |

---

## 七、应用资产、模型服务与多机协作 (Assets, Services & Multi-Machine)

| 中文标准术语 | English Standard Term | 定义与口径说明 |
| :--- | :--- | :--- |
| **机器** / **本机** / **远端机器** | **Machine** / **This Machine** / **Remote Machine** | Studio 界面与用户文档对算力设备的统一称呼（不与“节点 / Node”混用；仅 CLI 内部协议字段与命令参数保留 `node`）。 |
| **配对** / **配对码** | **Pairing** / **Pairing Code** | 将远端机器安全接入 Studio 的一次性授权流程与 6 位验证码；远端常驻守护程序在用户文案中称 **远端代理服务**（**Remote Agent**），中文不裸露 `agent`。 |
| **本地映射端口** | **Local Port Mapping** | 将远端模型服务安全映射到本机回环地址（`127.0.0.1`）供本地调用的功能；关闭动作称 **关闭映射**（不混称“断开隧道”，仅传输层称 `SSH 隧道`）。 |
| **跨机对比** / **离线快照** | **Cross-Machine Comparison** / **Offline Snapshot** | 同屏并排对比不同机器的测评报告，以及远端机器离线时展示的上次缓存硬件与资产信息。 |
| **推理** / **测评**（工作区） | **Inference** / **Benchmark** (Workspaces) | Studio 侧边栏顶部的双工作区切换器：**推理**聚焦硬件推荐与本地/远端运行（**总览 / 服务 / 模型 / 引擎**）；**测评**独立承载 **测评** 与 **报告**（中文不称“推理模式”）。 |
| **总览** / **模型** / **引擎** | **Overview** / **Models** / **Engines** | Studio 推理工作区的一级页面：**总览**展示硬件状态、运行中服务摘要与硬件推荐组合（支持一键下载与立即运行）；**模型**与**引擎**分别管理本地与可下载资产。 |
| **模型目录** | **Models Directory** | 仅指存放模型权重文件的磁盘文件夹路径（严格区分于 **可下载模型** 与 **模型列表**）。 |
| **可下载模型** / **可下载引擎** | **Downloadable Models** / **Downloadable Engines** | 内置目录中支持一键下载的模型或引擎清单（不称“模型目录”或“目录引擎”）。 |
| **模型列表** | **Model List** | 正在运行的模型服务通过 `/v1/models` 接口暴露的可用模型清单（不称“模型目录”）。 |
| **模型服务** / **引擎** | **Model Service** / **Engine** | 静态安装包与二进制称 **引擎**；已运行的推理进程实例称 **模型服务**（动作统一用 **启动 / 停止**，不称“开启引擎”）。 |
| **独立模型服务** / **遗留服务** / **已接管** | **Standalone Model Service** / **Orphaned Service** / **Adopted** | 独立于测评任务运行的模型服务；上次未正常退出的受管服务称 **遗留服务**（中文不称“孤儿进程”）；重启后自动重新接管称 **已接管**。 |
| **连接并核验** | **Connect & Verify** | 界面中连接并校验已有本地服务的标准表述（不向用户暴露内部词 `Bind / Rebind / 绑定`）。 |
| **服务地址** / **Web UI** | **Service Endpoint** / **Web UI** | 模型服务的 HTTP 访问地址与内置网页界面（中文统一称 **服务地址** 与 **Web UI**，不混用“网页/引擎网页/引擎界面”）。 |
| **启动预设** / **调优档位** | **Launch Preset** / **Tuning Profile** | 用户保存的命名启动参数组合称 **启动预设**；内置的「默认均衡 / 省内存 · 长上下文 / 高吞吐并发」模板称 **调优档位**。 |
| **最大并发数** | **Max Concurrency** | 模型服务允许同时处理的请求数上限（替代底层词“并发槽位 / 并行槽位 / Parallel Slots”）。 |
| **独占** / **有外部连接** / **受干扰** | **Exclusive** / **External Connections** / **Interfered** | 测评期间服务是否无外部客户端争抢资源的核验徽标。 |
| **局域网开放** | **LAN Exposed** | 服务监听 `0.0.0.0` 允许同局域网设备直接访问的状态徽标。 |
| **核验** / **校验** | **Verify** / **Validate (Checksum)** | **核验** 用于引擎资格、服务身份与测评证据审查；**校验** 用于文件 SHA-256 哈希与配置格式检查（不再混用“验证”）。 |
