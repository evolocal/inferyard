# AGENTS.md

默认简洁中文交流（代码标识符原样）；README、CHANGELOG、Git 提交信息与 PR 用英文。

> 高速迭代中允许破坏性更新；演进架构、契约或接口时优先单路径清理到位，不留无用历史兼容包袱。

## 核心宪章与权威入口

- 百年维护宪章与五项硬约束：[MAINTENANCE.md](MAINTENANCE.md)
- 桌面端交互与视觉哲学：[DESIGN.md](DESIGN.md)
- 贡献与双语术语协作规范：[CONTRIBUTING.md](CONTRIBUTING.md)、[report/glossary.md](report/glossary.md)
- 可执行网络与部署拓扑：[topology/topology.json](topology/topology.json)（Schema 见 [topology/topology.schema.json](topology/topology.schema.json)）
- 统一构建与验证任务清单：[mise.toml](mise.toml)

禁止在文档中镜像代码目录、任务命令表、契约数量、端口或设计数值；所有工程边界、零注释、文件行数预算、契约与拓扑一致性均由自动化测试强制执行。

## 安全与克制底线

- 凭据仅通过环境变量引用并在落盘前脱敏；严禁提交模型权重、引擎二进制、真实设备配置、缓存、本机路径或私有机名。
- 不自动重启模型服务，不越过主机锁或身份校验；缺测保持空值而不补零，原始证据只读封存。
- 接入新编码 Agent 或推理引擎时，优先通过 L7 Observability Proxy 无侵入采点与协议桥接，不依赖客户端自报指标（由可执行拓扑与治理测试守护）。
- 本地跨版本回归、批量历史验证或多份临时源码测试，统一用 [mise.toml](mise.toml) 的 `test:batch` 启动整批脚本，让所有子任务共享一份临时 Go 编译缓存，批次结束自动清理。
- 界面可见文本统一使用双语词条，不在界面平铺防御性免责文案；测试验证行为与语义。

## 专项流程指针

- 架构与测试完整性门禁：`.agents/skills/pluvy/SKILL.md`
- 代码全局简化与熵减调研：`.agents/skills/deslopify/SKILL.md`
- 跨平台真机多端联调与 E2E：`.agents/skills/multi-platform-e2e/SKILL.md`
- 跨平台多端批量测评：`.agents/skills/multi-node-benchmark/SKILL.md`
- 模型收录与证据入库：`.agents/skills/model-curation/SKILL.md`
- 本地推理引擎参数调优：`.agents/skills/engine-tuning/SKILL.md`
- 发版与预演：`.agents/skills/release/SKILL.md`（收到明确发版指令直接执行，仅在阻塞或要求预演时停下）

## 交付与人类边界

- 改动须在独立分支完成并在本地通过验证，禁止直接提交到主分支；除明确发版流程外，未经同意不推送远端、不操作 PR/tag、不改写共享远端存储。
- PR 须由仓库所有者账号合并；涉及用户入口或界面原则变更时同步核验对应 README 与相对链接（遵循 [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md)）。
- AI 辅助 PR 须遵守 [CONTRIBUTING.md](CONTRIBUTING.md) 并完整保留 [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md) 中的 `AI Disclosure`（准确填写工具与模型版本、具体用途，并经人类逐行审阅确认）。
- 改动涉及 Studio UI 时，须在 PR 描述中附上受影响界面与状态的真实截图（遵循 [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md)）。
- 收到合入授权将 PR 送入 Merge Queue 后，须持续跟进至 `MERGED`（被队列踢出时在授权范围内排查修复并重新入队），不得停在 `QUEUED` 即汇报完工。
- 汇报时简要说明改动内容、已执行检查与未验证范围。
