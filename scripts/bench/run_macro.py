#!/usr/bin/env python3
"""固定宏观负载 A/B 压测脚本（对应第一阶段冻结口径）。

用法：
  python3 scripts/bench/run_macro.py \
    --mock-source scripts/bench/mockbench/main.go \
    --bins baseline=/path/to/old --bins candidate=/path/to/new \
    --cycles 3 --out-dir /tmp/bench-out

- 多二进制时按 A,B,B,A 顺序交错运行 --cycles 轮，抵消机器负载慢漂移。
- 每个测量用独立临时目录与全新 SQLite 库，结束后删除临时库。
- 用后台线程每 10ms 采样进程 RSS，记录空闲 RSS 与压测期间峰值 RSS 增量。
- 同时测直连模拟上游的 RPS，用来判断绝对 RPS 波动是来自上游/桌面负载还是网关。
"""
import argparse
import http.client
import json
import os
import shutil
import signal
import statistics
import subprocess
import tempfile
import threading
import time

ADMIN_PASS = "BenchAdminPass123!"
MOCK_PORT = 18992
OCTO_PORT = 18088


def http_req(port, method, path, body=None, headers=None, timeout=60):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    h = dict(headers or {})
    data = json.dumps(body).encode() if body is not None else None
    if data is not None:
        h["Content-Type"] = "application/json"
    conn.request(method, path, body=data, headers=h)
    resp = conn.getresponse()
    raw = resp.read()
    status = resp.status
    conn.close()
    try:
        parsed = json.loads(raw) if raw else None
    except Exception:
        parsed = None
    return status, parsed, raw


def rss_mib(pid):
    out = subprocess.check_output(["ps", "-o", "rss=", "-p", str(pid)], text=True).strip()
    return int(out) / 1024.0


class RssSampler:
    def __init__(self, pid, interval=0.01):
        self.pid = pid
        self.interval = interval
        self.peak_mib = 0.0
        self.stop = threading.Event()
        self.thread = threading.Thread(target=self._run, daemon=True)

    def _run(self):
        while not self.stop.is_set():
            try:
                v = rss_mib(self.pid)
                if v > self.peak_mib:
                    self.peak_mib = v
            except Exception:
                return
            time.sleep(self.interval)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *_):
        self.stop.set()
        self.thread.join(timeout=2)


def load(mockbin, port, token, body, n, conc):
    url = f"http://127.0.0.1:{port}/v1/chat/completions"
    out = subprocess.check_output([
        mockbin, "-mode=load", "-url", url, "-body", body,
        "-token", token, "-n", str(n), "-conc", str(conc),
    ], text=True)
    return json.loads(out)


def measure_once(label, bin_path, mockbin, workdir):
    root = tempfile.mkdtemp(prefix=f"octo-bench-{label}-", dir=workdir)
    data_dir = os.path.join(root, "data")
    os.makedirs(data_dir, exist_ok=True)
    cfg = {
        "database": {"path": os.path.join(data_dir, "data.db"), "type": "sqlite"},
        "log": {
            "access": {"enabled": False, "slow_threshold_ms": 3000},
            "caller": False, "format": "console", "level": "warn",
            "relay": {"summary": False}, "stacktrace_level": "error",
        },
        "server": {"host": "127.0.0.1", "port": OCTO_PORT},
        "startup": {"cache_init_timeout_seconds": 120},
    }
    cfgp = os.path.join(data_dir, "config.json")
    with open(cfgp, "w") as f:
        json.dump(cfg, f)

    env = dict(os.environ)
    env.update({
        "HTTP_PROXY": "", "HTTPS_PROXY": "", "http_proxy": "", "https_proxy": "",
        "NO_PROXY": "*", "no_proxy": "*", "OCTOPUS_BOOTSTRAP_PASSWORD": ADMIN_PASS,
    })
    logp = os.path.join(root, "octo.log")
    logf = open(logp, "wb")
    p = None
    try:
        t0 = time.perf_counter()
        p = subprocess.Popen([bin_path, "start", "--config", cfgp], cwd=root, env=env, stdout=logf, stderr=subprocess.STDOUT)
        deadline = t0 + 60
        while time.perf_counter() < deadline:
            if p.poll() is not None:
                raise RuntimeError(f"{label} exited early: {open(logp, errors='replace').read()[-800:]}")
            try:
                s, _, _ = http_req(OCTO_PORT, "GET", "/api/v1/user/status", timeout=2)
                if s < 500:
                    break
            except Exception:
                pass
            time.sleep(0.003)
        else:
            raise RuntimeError(f"{label} not ready within 60s")

        s, data, raw = http_req(OCTO_PORT, "POST", "/api/v1/user/login",
                               {"username": "admin", "password": ADMIN_PASS, "expire": 86400})
        if s != 200 or not data or data.get("code") != 200:
            raise RuntimeError(f"login failed: {s} {raw[:200]}")
        tok = data["data"]["token"]
        auth = {"Authorization": f"Bearer {tok}"}
        s, ch, raw = http_req(OCTO_PORT, "POST", "/api/v1/channel/create", {
            "name": "mock-go-ch", "type": 0, "enabled": True,
            "base_urls": [{"url": f"http://127.0.0.1:{MOCK_PORT}/v1", "delay": 0}],
            "keys": [{"channel_key": "sk-mock-key", "enabled": True}],
            "model": "mock-model", "custom_model": "", "auto_sync": False, "auto_group": 0, "proxy_mode": "direct",
        }, headers=auth)
        if s != 200:
            raise RuntimeError(f"channel create failed: {s} {raw[:300]}")
        ch_id = ch["data"]["id"]
        s, _, raw = http_req(OCTO_PORT, "POST", "/api/v1/group/create", {
            "name": "mock-model", "mode": 1,
            "items": [{"channel_id": ch_id, "model_name": "mock-model", "priority": 1, "weight": 1}],
        }, headers=auth)
        if s != 200:
            raise RuntimeError(f"group create failed: {s} {raw[:300]}")
        s, ak, raw = http_req(OCTO_PORT, "POST", "/api/v1/apikey/create",
                             {"name": "bench-key", "enabled": True}, headers=auth)
        if s != 200:
            raise RuntimeError(f"apikey create failed: {s} {raw[:300]}")
        api_key = ak["data"]["api_key"]
        time.sleep(2)
        idle_rss = rss_mib(p.pid)

        ns_body = json.dumps({"model": "mock-model", "stream": False, "messages": [{"role": "user", "content": "hi"}]})
        st_body = json.dumps({"model": "mock-model", "stream": True, "messages": [{"role": "user", "content": "hi"}]})

        sampler = RssSampler(p.pid)
        with sampler:
            direct_ns = load(mockbin, MOCK_PORT, "", ns_body, 3000, 16)
            relay_ns = load(mockbin, OCTO_PORT, api_key, ns_body, 3000, 16)
            direct_st = load(mockbin, MOCK_PORT, "", st_body, 2000, 16)
            relay_st = load(mockbin, OCTO_PORT, api_key, st_body, 2000, 16)
            relay_ns_c1 = load(mockbin, OCTO_PORT, api_key, ns_body, 1000, 1)
            relay_st_c1 = load(mockbin, OCTO_PORT, api_key, st_body, 500, 1)
            rss_after_mib = rss_mib(p.pid)

        # 硬校验：任何错误或非预期字节数直接作废本轮，绝不把错误处理速度当吞吐
        expected_ns_bytes = 279.0
        expected_st_bytes = 18139.0
        for name, m, exp_b in [
            ("direct_ns", direct_ns, expected_ns_bytes), ("relay_ns", relay_ns, expected_ns_bytes),
            ("direct_st", direct_st, expected_st_bytes), ("relay_st", relay_st, expected_st_bytes),
            ("relay_ns_c1", relay_ns_c1, expected_ns_bytes), ("relay_st_c1", relay_st_c1, expected_st_bytes),
        ]:
            if m["errors"] != 0 or m["ok"] != m["n"] or abs(m["avg_bytes"] - exp_b) > 1:
                raise RuntimeError(f"invalid sample {name}: {m} (expected avg_bytes={exp_b})")

        res = {
            "idle_rss_mib": round(idle_rss, 2),
            "peak_rss_during_load_mib": round(sampler.peak_mib, 2),
            "load_rss_delta_mib": round(sampler.peak_mib - idle_rss, 2),
            "rss_after_load_delta_mib": round(rss_after_mib - idle_rss, 2),
            "direct_ns_rps": direct_ns["rps"], "direct_ns_p95_ms": direct_ns["p95_ms"],
            "relay_ns_rps": relay_ns["rps"], "relay_ns_p95_ms": relay_ns["p95_ms"], "relay_ns_max_ms": relay_ns["max_ms"], "relay_ns_wall_ms": relay_ns["wall_ms"],
            "relay_ns_errors": relay_ns["errors"],
            "direct_st_rps": direct_st["rps"], "direct_st_p95_ms": direct_st["p95_ms"],
            "relay_st_rps": relay_st["rps"], "relay_st_p95_ms": relay_st["p95_ms"], "relay_st_max_ms": relay_st["max_ms"], "relay_st_wall_ms": relay_st["wall_ms"],
            "relay_st_errors": relay_st["errors"],
            "relay_ns_c1_p50_ms": relay_ns_c1["p50_ms"], "relay_ns_c1_rps": relay_ns_c1["rps"],
            "relay_st_c1_p50_ms": relay_st_c1["p50_ms"], "relay_st_c1_rps": relay_st_c1["rps"],
        }

        tsig = time.perf_counter()
        p.send_signal(signal.SIGTERM)
        p.wait(timeout=30)
        res["post_load_shutdown_ms"] = (time.perf_counter() - tsig) * 1000
        p = None
        return res
    finally:
        if p is not None:
            p.kill()
            p.wait(timeout=10)
        logf.close()
        shutil.rmtree(root, ignore_errors=True)


def summarize(samples):
    out = {}
    keys = [k for k in samples[0] if isinstance(samples[0][k], (int, float))]
    for k in keys:
        vals = [s[k] for s in samples]
        out[k] = {
            "median": round(statistics.median(vals), 2),
            "min": round(min(vals), 2),
            "max": round(max(vals), 2),
        }
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--mock-source", required=True)
    ap.add_argument("--bins", action="append", required=True, help="label=/path/to/binary（可多次传入，顺序交错）")
    ap.add_argument("--cycles", type=int, default=3)
    ap.add_argument("--out-dir", required=True)
    args = ap.parse_args()

    os.makedirs(args.out_dir, exist_ok=True)
    # 启动前确认两个端口均无残留监听进程，绝不复用不明进程
    import socket
    for port in (MOCK_PORT, OCTO_PORT):
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sk:
            sk.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            try:
                sk.bind(("127.0.0.1", port))
            except OSError as e:
                raise RuntimeError(f"port {port} already occupied before benchmark: {e}")

    mockbin = os.path.join(args.out_dir, "mockbench")
    subprocess.run(["go", "build", "-o", mockbin, args.mock_source], check=True)
    mock_log = open(os.path.join(args.out_dir, "mock_server.log"), "wb")
    mock_proc = subprocess.Popen([mockbin, "-mode=server", "-addr", f"127.0.0.1:{MOCK_PORT}"], stdout=mock_log, stderr=subprocess.STDOUT)
    time.sleep(0.5)
    # 确认 mock 上游直接可达且返回精确 279 字节
    probe = load(mockbin, MOCK_PORT, "", '{"model":"mock-model","stream":false}', 10, 1)
    if probe["errors"] != 0 or abs(probe["avg_bytes"] - 279.0) > 0.01:
        mock_proc.kill()
        mock_proc.wait()
        raise RuntimeError(f"mock server self-check failed: {probe}")

    labels = []
    paths = {}
    for spec in args.bins:
        lbl, pth = spec.split("=", 1)
        labels.append(lbl)
        paths[lbl] = os.path.abspath(pth)

    # 单二进制顺序测；双二进制按 A,B,B,A 交错跑 cycles 轮
    if len(labels) == 1:
        seq = labels
    elif len(labels) == 2:
        a, b = labels
        seq = [a, b, b, a] * args.cycles
    else:
        seq = labels * args.cycles

    samples = {lbl: [] for lbl in labels}
    try:
        _run_benchmark_loop(labels, seq, paths, mockbin, args, samples)
    finally:
        mock_proc.terminate()
        mock_proc.wait(timeout=10)
        mock_log.close()
    _write_outputs(labels, samples, args.out_dir)


def _run_benchmark_loop(labels, seq, paths, mockbin, args, samples):
    raw_path = os.path.join(args.out_dir, "macro_samples.jsonl")
    if os.path.exists(raw_path):
        os.remove(raw_path)
    with open(raw_path, "a") as rawf:
        for i, lbl in enumerate(seq):
            r = measure_once(lbl, paths[lbl], mockbin, args.out_dir)
            r["seq_index"] = i
            samples[lbl].append(r)
            rawf.write(json.dumps({"label": lbl, **r}) + "\n")
            rawf.flush()
            print(f"[{i+1}/{len(seq)}] {lbl}: ns={r['relay_ns_rps']:.0f}RPS(p95={r['relay_ns_p95_ms']:.2f}ms) "
                  f"st={r['relay_st_rps']:.0f}RPS(p95={r['relay_st_p95_ms']:.2f}ms,max={r['relay_st_max_ms']:.0f}ms) "
                  f"direct_ns={r['direct_ns_rps']:.0f} direct_st={r['direct_st_rps']:.0f} "
                  f"rss_delta={r['load_rss_delta_mib']:.1f}MiB", flush=True)

def _write_outputs(labels, samples, out_dir):
    summary = {lbl: summarize(s) for lbl, s in samples.items()}
    with open(os.path.join(out_dir, "macro_summary.json"), "w") as f:
        json.dump(summary, f, indent=2)

    metric_labels = [
        ("relay_ns_rps", "非流 RPS (c16)"),
        ("relay_ns_p95_ms", "非流 p95 ms (c16)"),
        ("relay_st_rps", "100-delta 流 RPS (c16)"),
        ("relay_st_p95_ms", "流 p95 ms (c16)"),
        ("direct_ns_rps", "直连上游非流 RPS"),
        ("direct_st_rps", "直连上游流 RPS"),
        ("load_rss_delta_mib", "负载峰值 RSS 增量 MiB"),
        ("idle_rss_mib", "空闲 RSS MiB"),
        ("post_load_shutdown_ms", "压测后停机 ms"),
    ]
    lines = ["| 指标 | " + " | ".join(labels) + " |", "|---|" + "---:|" * len(labels)]
    for k, title in metric_labels:
        cells = []
        for lbl in labels:
            m = summary[lbl][k]
            cells.append(f"{m['median']:.2f} ({m['min']:.2f}–{m['max']:.2f})")
        lines.append(f"| {title} | " + " | ".join(cells) + " |")
    table = "\n".join(lines) + "\n"
    with open(os.path.join(out_dir, "macro_summary.md"), "w") as f:
        f.write(table)
    print("\n" + table)


if __name__ == "__main__":
    main()
