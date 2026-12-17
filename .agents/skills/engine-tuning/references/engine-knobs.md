# InferYard 各引擎调优参数速查（与源码对齐）

> 以下默认参数与替换规则对照 `internal/preparation/launch.go`、`serve_params_args.go` 与 `internal/embedded/data/local_engine/mlx_server.py` 核实；引擎升级后以实测 `--help` 与启动日志为准。

## 1. 通用限制（`matrix_plan.groups[].variants[].args`）

- 最多 **32** 个 token，不能为空或含换行。
- **严禁写入 `variants[].args`**（会被 `SanitizeExtraArgs` 拒绝）：
  - 上下文与端口：`--port`、`-p`、`-c`、`--ctx-size`、`--context-length`、`--max-model-len`（上下文长度一律放 `groups[].context_sizes`）
  - 凭证类：`--api-key`、`--token`、`--hf-token`、`-hft`、含 `user:pass@` 的 URL
  - 非回环地址：`--host` / `-H` 仅允许 `127.0.0.1`

## 2. 各引擎默认参数、可调项与暗坑

| `family` | InferYard 正式模式默认参数 | 可就地替换 / 常用调优项 | 关键暗坑与注意 |
|---|---|---|---|
| `llama-cpp` | `-ngl 99`（CPU 为 `0`）`-c <ctx> -np 1 --metrics --no-context-shift` | **可替换**：`-ngl`、`-t`、`-fa`、`-ctk`、`-ctv`、`-np`<br>**透传常用**：`-b`、`-ub`、`--no-mmap`、`--mlock`、`-lzm`、`-lv 4`、`-md`、`--spec-draft-n-max`、`--spec-type` | - KV 量化（如 `-fa on -ctk q8_0 -ctv q8_0` 或 `q4_0`）属**有损档**，需同时看 `zh-core` 质量与长文 prefill<br>- 新版 `llama.cpp`（如 `b13171`）已移除 `--draft-max`，改用 `--spec-draft-n-max` + `--spec-type draft-mtp`（或 `draft-simple`）；`b13171` 默认已开启 Flash Attention 且 `-lzm auto` 已按需懒加载 PLE；默认 `-lv 3` 省略层数与 KV 类型日志，需完整启动日志实证时可追加 `-lv 4`<br>- 低内存 Windows 环境常需 `--no-mmap` |
| `mlx-lm` | 正式测评走内嵌 `local_engine/mlx_server.py`（`--model` / `--max-model-len` / `--served-model-name`） | **可替换（受控白名单）**：`--kv-bits`（`4`/`8`）、`--kv-group-size`、`--quantized-kv-start`、`--prefill-step-size`、`--max-kv-size`；外加模型量化变体与 macOS `iogpu.wired_limit_mb` | - 组合与缓存约束：`--kv-group-size` 与 `--quantized-kv-start` 必须配合 `--kv-bits` 使用；`--kv-bits` 与 `--max-kv-size` 互斥（MLX `RotatingKVCache` 不支持量化）；自带 `RotatingKVCache`（如部分滑动窗口模型）在启动期会直接拒绝 `--kv-bits`，自定义 `make_cache()` 不接收 `max_kv_size` 的模型启动期会拒绝 `--max-kv-size`<br>- 启动时对照 `stream_generate` / `generate_step` 显式签名及模型缓存兼容性校验，仅确认项写入 `/version` 的 `verified_tuning`（仅经 `**kwargs` 透传或无法判定缓存支持时保留 `unverified`）<br>- 白名单外或非法组合会被 `mlx_lm_extra_args_unsupported` 拦截；旧版远程二进制未升级时仍仅支持基础 6 参数 |
| `omlx` | `serve --model-dir <model> --no-hf-cache --headless --max-concurrent-requests 1 --no-cache` | **可替换**：`--max-concurrent-requests`、`--memory-guard`、`--memory-guard-gb`、`--hot-cache-max-size`、`--paged-ssd-cache-max-size`、`--paged-ssd-cache-dir`、`--base-path` | - 正式测评默认加了 `--no-cache`（保冷启公平）；测会话缓存/热恢复收益须另起探索轨对比<br>- SSD 缓存只优化重复前缀 TTFT，不提稳态每 token decode |
| `vllm` | `--max-model-len <ctx> --max-num-seqs 1` + macOS/CPU 自动加 `--enforce-eager` + `--gpu-memory-utilization 0.40` | **可替换**：`--gpu-memory-utilization`、`-tp`/`--tensor-parallel-size`、`--kv-cache-dtype`、`--max-num-seqs` | - **暗坑**：默认 `--gpu-memory-utilization 0.40` 偏保守，大上下文或大模型可按可用内存上调（如 `0.65` / `0.75`）<br>- macOS 仅 `vllm-metal` 支持 MLX 格式目录模型 |
| `ninfer` | Standalone 模式默认 `--max-context <ctx> --kv-dtype int8`；检测到 MTP 自动加 `--spec mtp --draft-tokens 4 --adaptive-mtp` | KV 精度（`--kv-dtype`）、投机草稿长度（`--draft-tokens`）、显存/专家缓存与 chunk 预算 | - 当前 `startupNinfer` 仅开放 Standalone 路径（Windows 独显），不走常规 formal local candidate<br>- 调整 KV/投机参数后务必核对启动日志实际生效项 |
| `polystrata` / `strata` | `--engine strata --config <config.json>` | 调优项写在配置文件中（而非零散 CLI 参数） | - 不要试图通过 `extra_args` 覆盖配置文件内部推理参数 |

### Qwen4-35B-A3B（`llama-cpp`）实测调优要点

基于 Apple M5 Pro 64 GB 统一内存 + 官方 `llama.cpp b13171`（`32K` 上下文、`zh-core v3.1.0`、`reasoning_mode=on`，4 轮 16 个 trial）实证：

- **MTP 草稿长度优先测 `k=1/2`（`k=2` 达峰，勿直接用默认 `k=4`）**：搭配 `mtp-Qwen4-35B-A3B-Q8_0.gguf`（`--spec-type draft-mtp --spec-draft-n-max <k>`）时，`k=2` 达到输出吞吐峰值（`+31.8% ~ +32.3%`，`p50 -23.5%`，额外进程内存约 `+3.3 ~ +3.4 GiB`），`k=1` 次之（`+26.4%`），`k=3/4` 回落至 `+22.0% / +8.2%`。MTP 模式下 `decode_tps` 缺测（统一按 `output_tps` 对照），且批校验微小数值漂移可能导致极少数边界题变化（实测 `118/120` vs 基线 `120/120`）。
- **保持默认 `-lzm auto`，避免 `-lzm off`**：`b13171` 默认 `-lzm auto` 已按需懒加载 Qwen4 PLE 词表且默认已开启 Flash Attention；实测 `-lzm on` 与 `-fa on` 均无额外收益，而 `-lzm off` 徒增 `+4.41 GiB` 进程内存且无提速。
- **`32K` 混合注意力 MoE 慎用 KV 缓存量化**：在 `32K` 上下文下，`-ctk/-ctv q8_0` / `q4_0`（**有损档**）仅省 `0.41–0.65 GiB` 内存，反而令输出吞吐略降约 `1.3%`（`q4_0` 还会引入新错题）；仅在更大上下文或内存紧迫时再单独评估。

## 3. 单变量 `matrix_plan` 示例（`llama-cpp` KV 精度对比）

```json
{
  "schema_version": 3,
  "run_id": "tune-kv-sweep-r1",
  "node": "<target-node>",
  "suite": "zh-core",
  "reasoning_mode": "on",
  "smoke": {
    "suite": "zh-smoke",
    "min_pass_rate": 0.75
  },
  "preflight": {
    "min_available_ram_gib": 16.0
  },
  "groups": [
    {
      "id": "kv-sweep-32k",
      "engines": [
        {
          "name": "llama-cpp-metal",
          "path": "/path/to/engines/llama-cpp/llama-server",
          "family": "llama-cpp"
        }
      ],
      "models": [
        {
          "name": "target-model",
          "path": "/path/to/models/target-model.gguf"
        }
      ],
      "context_sizes": [32768],
      "variants": [
        { "label": "baseline", "args": [] },
        { "label": "fa-on", "args": ["-fa", "on"] },
        { "label": "fa-kv-q8", "args": ["-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"] },
        { "label": "fa-kv-q4", "args": ["-fa", "on", "-ctk", "q4_0", "-ctv", "q4_0"] }
      ]
    }
  ]
}
```

> 请按目标机实际硬件容量调整 `preflight` 阈值与资产路径。先用 `matrix_validate` 做静态校验（不启动模型），确认无误后在目标节点执行 `inferyard matrix run`；成功 trial 的参数实证请读证据目录内封存的 `startup_parameters` 观测（原始 `engine.log` 在成功后会被清理）。若 `fa-kv-q8` 过 `zh-core` 质量门并需评估 `64K / 128K / 256K` 长上下文 **预填充速度**、**解码速度** 与 **输入耗时**，可直接在 `matrix_plan` 中使用 `suite: "zh-context-speed"`（自动冻结 5 次重复 batch，限定 `llama-cpp`、`reasoning_mode: "off"`（未填默认 `off`）、`context_sizes` 属 `{65536, 131072, 262144}` 且启动参数须符合白名单、禁止 `--alias` / `--reasoning` / `-np` 等；结果在 `matrix-summary.json` 输出 `prefill_tokens_per_second`、`prefill_time_seconds`、`prompt_tokens`、`valid_samples`）；独立单次测速仍可走 `inferyard plan --preset context-speed --config <config> --out <plan_dir>` + `inferyard run --plan <plan_dir> --output-root <results_dir>`。
