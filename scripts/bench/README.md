# 固定宏观压测尺子（P0 冻结度量口径）

用于验证「运行速度 +200%」与「工作负载内存增量 -70%」的可复现工具，不修改仓库 Makefile 或 CI 门禁。

## 组成

- `mockbench/main.go`：Go 模拟上游 + 固定负载发生器（非流 279B 响应、100-delta SSE 18,139B 响应、50 次预热、固定并发工作池）。支持 `-mode=server` 与 `-mode=load`。
- `run_macro.py`：自包含 Python3 脚本（仅标准库），自动起临时实例、建渠道/分组/APIKey、测量直连上游与经网关的 RPS/p50/p95、后台 10ms 采样峰值 RSS 与负载增量 RSS、停机时间。传入两个二进制时按 `A,B,B,A` 顺序交错多轮，输出中位数与离散区间。

## 复现方式

```bash
go build -o /tmp/mockbench ./scripts/bench/mockbench
python3 scripts/bench/run_macro.py \
  --mock-source scripts/bench/mockbench/main.go \
  --bins baseline=/tmp/octopus-baseline-bin \
  --bins candidate=/tmp/octopus-candidate-bin \
  --cycles 3 --out-dir /tmp/octopus-macro-ab
```

## 冻结目标口径

- 运行速度 +200%：非流并发 16 ≥ 24,500 RPS（基线 8,165）、100-delta 流并发 16 ≥ 1,400 RPS（基线 452–466），且 p95 不高于基线（非流 ≤3.22ms、流 ≤7.38ms）。
- 负载内存增量 -70%：峰值 RSS − 空闲 RSS ≤ 19MiB（基线增量 63–85MiB）。同时报告空闲 RSS 绝对值。

## 尺子口径更正说明（2026-12-28 复核）

1. 早期报告中的「基线流式 452–466 RPS（仅直连 1.18%）」与当时的 `p50=3.75ms, p95=7.38ms, p99=13.36ms` 数学不一致（p99 仅 13ms 时按并发 16 算 RPS 应在 ~3,700 量级）。复核表明该次测量的总墙钟被极个别长尾请求拉长，而旧输出没有 `max_ms` 字段，未能暴露离群值。在当前干净循环环境下用同一模拟上游与原版 `93f0ebe` 二进制复测，流式中位约 2,600–3,900 RPS（p95 6.5–12ms）。
2. 因此本工具在每次输出中强制附带 `max_ms` 与 `wall_ms`，并对 `errors==0` 与精确响应字节数（非流 279B、流 18,139B）做硬校验，失败直接报错退出。正式考核统一使用本工具在当前干净环境重新冻结的同机基线，不用 465 RPS 作为对比分母。
