# Node Dispatch Payloads

## 正式模板（formal）

把 `<...>` 替换后整段作为节点任务指令发送（适用于任意远程代理、SSH 编排器或自动化执行通道）。计划 JSON 原样内嵌，节点不得修改。

````text
【多端正式批测】run_id=<RUN_ID> · <NODE>

你是执行节点，只做下面 3 步，不做任何判断、不改计划、不加测、不停下来提问。版本由计划里的 `expected_version` 校验，无需另查。

1. 把下面的计划原样写入 <PLAN_PATH>：

```json
<PLAN_JSON>
```

2. 以非交互方式托管运行长任务并等待退出（获取退出码与标准输出）：
   command: inferyard
   args: ["matrix", "run", "--plan", "<PLAN_PATH>", "--out", "<OUT_DIR>"]
3. 任务结束后回报：
   - 退出码和 stdout 最后一行 JSON
   - 仅当该 JSON 含 `details.summary` 时，附上该文件全文（否则目录里的 summary 可能是上一次的）
   - 退出码为 2 时附上 stderr 中的 `[matrix]` 行

不要重试，也不要删除 <OUT_DIR>；是否续跑由协调端决定。
````

续跑指令（协调端确认环境已修复后发送给同一节点）：

```text
环境已修复。用同一计划和同一目录续跑：重复第 2、3 步，不要修改 <PLAN_PATH>，不要清空 <OUT_DIR>。
```

## 探索模板（exploration）

```text
【多端探索】<NODE> · <主题>
目标：<例如：确认目标节点可稳定运行的量化版本并试跑 zh-smoke>
约束：不覆盖全局安装；不自动重启模型服务；不越过 HostLock；结束后停掉自己起的服务。新装受管引擎必须走 `inferyard engine prepare` / `prepare-venv` / `prepare-polystrata` 落盘到工作区 `engines/`，禁止手搓 `uv venv`、手动解压或把外部二进制清单放进 `engines/`。
产出：结论 + 可直接写进 matrix 计划的 engines/models 条目（绝对路径、family）。
本轮结果不进正式榜单。
```

## 平台前置与恢复步骤

正式轨道原则上不在 `matrix run` 之外做额外系统修改；唯一常见例外是 macOS 超大模型测试确需临时抬高 GPU wired 内存上限时（`matrix run` 本身不执行 `sudo`）：

| 适用场景 | 第 2 步之前 | 第 3 步回报之前（无论成功或失败） |
| --- | --- | --- |
| macOS 大模型高显存占用组（按需） | `sudo sysctl iogpu.wired_limit_mb=<LIMIT_MB>` | `sudo sysctl iogpu.wired_limit_mb=0` |

升级 CLI、清理残留进程、按正式命令安装引擎（`engine prepare` / `prepare-venv` / `prepare-polystrata`）、下载模型、`assets scan` 均属于准备工作，应通过探索/准备任务单独完成，不得混入正式批测步骤。
