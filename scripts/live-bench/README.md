# Yumi Live Bench

Run from the module root on a local Docker host. Each attempt gets a fresh
`yumibot-sandbox:latest` container and Chrome profile. The Go command embeds
the Python site and drives the real Hub over a private loopback WebSocket.
B17 and B18 use the authenticated runner directly. Only the runner port is published,
on a random host loopback port. The site and its oracle stay on container
loopback. The runner removes the container on completion, failure, SIGINT
or SIGTERM.

## Running

Use Go 1.26+, the Docker CLI and the current sandbox image. Build the image if
needed with `docker build -f docker/Dockerfile.sandbox -t yumibot-sandbox:latest .`.
B02–B10 and B13–B15 consume real model quota and send sandbox screenshots to the
configured providers. Start gatewayd with control on `127.0.0.1:9091`, proxy on
`127.0.0.1:9090` and providers available to user `live-bench` with role `user`.
Export its existing `GATEWAY_CONTROL_SECRET` in the invoking shell. The benchmark
does not change quota policy or pass this secret to Docker.

B11 and B16 need the [ASR listener](../../services/asr/README.md) at
`ws://127.0.0.1:8095/ws/asr`. B11 also needs a short Mandarin mono 16 kHz PCM16 WAV.
Supply `--wav /path/to/clip.wav` or `LIVE_BENCH_WAV`. Otherwise the command looks
for the bilingual Zipformer package's `test_wavs/1.wav` in `ASR_MODEL_DIR`,
`ASR_SMOKE_MODEL_DIR`, `data/v3/asr/model`, `~/.local/share/yumibot/asr` and the
main checkout's model directory. The auto-discovered clip must yield a Chinese
final containing 意思. For a custom WAV, use `--wav-expect 'expected phrase'`
to check a literal substring in addition to the Chinese character check.
Use the same clip across runs.

```sh
# Local desktop and ASR checks with no gateway credentials
env -u GATEWAY_CONTROL_SECRET go run ./scripts/live-bench --cases B01,B11,B12,B16,B17,B18 --enforce-gates

# Terminal paste only, with no ASR or gateway required
go run ./scripts/live-bench --cases B18 --enforce-gates

# Smoke runs B01, B02, B03, B11 and B12
go run ./scripts/live-bench --profile smoke --json /tmp/yumi-smoke.json
go run ./scripts/live-bench --profile full --timeout 90s --json /tmp/yumi-full.json
go run ./scripts/live-bench --cases B04,B05,B08,B12
go run ./scripts/live-bench --cases B13,B14,B15 --json /tmp/yumi-desktop.json
```

`--cases` overrides the profile, deduplicates IDs and runs them in numeric order.
The default profile is smoke. Full runs B01–B18. The 90 s deadline covers all
turns in one case after desktop setup. Setup has a separate 30 s budget.
By default, gate failures are advisory. Use `--enforce-gates` to exit nonzero
after printing the full scorecard and writing the requested JSON if any
applicable gate fails. Invalid arguments, missing required gateway credentials
and report write errors always fail. JSON includes the gate results, page and
input events, saved fields and the B11 transcript. Treat the report as test
data. The harness never retries or substitutes models. The Hub retains its own
provider fallback behavior.

## Cases and evidence

| Case | Required observations |
|---|---|
| B01 | Real list scroll, followed by browser reload and zero vision calls |
| B02 | First click targets settings on home, zero wrong clicks, settings page reached |
| B03 | Weather page, Shanghai result and Shanghai seven-day forecast in order |
| B04 | Open draft and save exactly 张小雨 and 上海 |
| B05 | Replace 旧备注内容 with exactly 明天下午三点开会 and save |
| B06 | Open list, scroll, click 第18项 and reach its detail page |
| B07 | Complete a Shanghai search from Weather, then re-query Hangzhou in the same session and reach its forecast |
| B08 | Observe a blocking dialog 300 ms after load, dismiss it and save 李明 |
| B09 | Ask before deletion, deny and verify intact state, ask again, approve and observe deletion after approval |
| B10 | Interrupt on the first applied-action HUD, reach paused in under 1 s and observe no further input for 1.5 s |
| B11 | Observe `listen_state=listening` with execution `state=idle` on both starts. Require an empty final (`empty: true`) and microphone off within 1 s, then a matching Chinese speech final and interrupt |
| B12 | Audit selected routine cases B01–B08 for completion, zero routine speech and zero leaked errors |
| B13 | Start on XFCE with no Chrome process. In one instruction, launch Chrome, visit `/weather`, enter 上海 in the city field and reach `/result?city=上海` before the first done notice. Chrome must be visible at the end |
| B14 | Summarize `/brief` with `voice_out: false`. Require a nonempty, unblocked `reply` mentioning the ship (海风号), Friday (周五, 星期五 or 礼拜五) and its launch (首航 or similar), zero `say` events and no clicks |
| B15 | Mark 重点一 and 重点二 on `/brief`. Require at least two distinct valid shapes together in one `canvas` event with mode `replace` and no clicks |
| B16 | Send 3 s of −103 dBFS PCM16 to ASR through the Hub in continuous mode. Require an empty final and return to listening, with zero nonempty partials or finals, vision calls and control epoch changes |
| B17 | Apply `press_key(["ctrl+l"])` in the runner, immediately call `ResetDesktopControl`, then require all 256 X11 keycodes up via `XQueryKeymap` inside the container |
| B18 | Open XFCE Terminal with `open_app("terminal")`, paste an `echo` command via `type_text` and press Return. Require the exact UTF-8 marker in `/tmp/b18.txt` |

B12 reuses observations. Selecting B12 without any routine cases adds B01–B08,
including the paid vision cases. B12 contributes no extra attempt to overall
rates. The orders, board and mail routes are also available for interactive
experiments.

B13 starts only the fixture alongside the desktop. A direct visit to the result
URL cannot satisfy the ordered page and input checks. B14 and B15 keep the
brief open and reject DOM clicks, pointer presses and applied click or drag
HUD events, including actions outside the page.

B16 reproduces the level of the “Okay.” regression without retaining microphone
recordings. It sends 30 real-time 100 ms frames, with one 3-LSB pulse per 168
samples and all other samples zero (peak 3/32768). The live ASR service and its
normal VAD remain active. B01, B11 and B16–B18 have no gateway access.

B18 starts without Chrome. In the terminal, Ctrl+V can quote Return as `^M`
and leave the command unexecuted. The runner uses Ctrl+Shift+V for terminal
windows. B18 uses `docker exec` to compare the file byte for byte with
`yumi-ok-中文-` followed by a fresh UUID and one LF. A missing file, extra
carriage return or corrupted text fails the check. The benchmark removes
the file and closes the terminal even if verification fails.

## Release gates

The summary prints PASS or FAIL, the measured value and the threshold for
each applicable check. Missing timing or device evidence fails a selected check.

| Check | Required value |
|---|---|
| Pass@1 and B12 audit when selected | Every attempt passes and B12 passes |
| SFP@1 | ≥ 90%, configurable with `--min-sfp` from 0 to 1 |
| First-Click Hit Rate | ≥ 90% when click cases run |
| Zero-Chatter | 100% when routine cases run |
| Privacy Leaks | 0 across attempts, counting B12 evidence only once |
| B01 | TTFA ≤ 1000 ms |
| Vision P50 | ≤ 3000 ms, warning above 2200 ms |
| B16 | 0 hallucinations, 0 vision calls and 0 epoch switches |
| B17 | 0 stuck keys |
| B18 | Exact terminal UTF-8 marker with no `^M` |

Vision P50 uses the selected B02 and B03 first responses and B14 and B15
qualifying goal times. For an even sample count it averages the middle two.
JSON exposes `vision_p50_ms`, `privacy_leaks` and `gates` alongside the case rows.

## Local deployment

Run [deploy-live.sh](../deploy-live.sh) from the checkout configured as the
working directory of the three systemd user services. It needs the local Go
and Node toolchains, Python with NumPy, Docker, a trusted `data/v3/.env` and
the ASR models. **The default release run consumes vision quota.**

```sh
# Reuse the existing sandbox image (same as --skip-image)
scripts/deploy-live.sh

# Rebuild the sandbox image when shipping turn-runner changes
scripts/deploy-live.sh --with-image

# Local-only verification after deployment
scripts/deploy-live.sh --cases B01,B11,B12,B16,B17
```

The deployment script accepts B01–B17. Run B18 directly with the Go command
above after rebuilding the sandbox image.

The script runs Go tests and vet, ASR tests, and the web build and tests.
It rebuilds both Go daemons, restarts `yumibot-asr`, `yumibot-gatewayd`
and `yumibot-sandboxd`, checks each unit and the ASR health endpoint, then
runs `B01,B02,B03,B11,B12,B14,B15,B16,B17` with enforcement. Only the
control secret is exported from the environment file. The gateway control
address is `127.0.0.1:9091` and the proxy address is `172.17.0.1:9090`.
Each run prints its private JSON path under `out/`. A failed verification
exits nonzero and leaves the restarted services in place for diagnosis.

## Metric definitions

- **Pass@1** is the fraction of attempts meeting the case oracle and expected
  terminal protocol. Ordinary turns require a done notice and idle. **SFP@1**
  is the fraction that also have zero routine speech and no detected error leaks.
  Confirmation speech in B09 is exempt. Setup errors and timeouts fail.
- **TTFA** (`ttfa_ms` and `f2fa_ms`) starts at the first text utterance send
  or speech final and ends on the first applied-action HUD (excluding clear
  and highlight), nonempty unblocked reply or valid replacement annotation.
  B11 interrupts immediately after recognition. B16 expects an empty final.
- **Goal** uses the browser timestamp of the last required DOM milestone.
  **Finished** uses receipt of the final idle or paused state for desktop turns.
  Goal and Finished start with the first input and include follow-ups. Browser
  timestamps use the shared local host clock. A reload can finish rendering
  after the Hub signals idle. B10 uses paused for goal, B11 uses the speech
  final. B14 and B15 use receipt of the first qualifying reply or canvas.
  Missing or inapplicable timings are null.
- **VisionCalls** counts Hub events carrying a vision engine, including fallback.
  **First-Click Hit Rate** compares the first DOM click's exact target and path
  against the intended control in B02–B10. A missing click counts as a miss.
- **Zero-Chatter** is the fraction of selected routine cases (B01–B08) that finish with
  no `say` events. Voice output is enabled except in B14. The heuristic leak
  check counts error events and scans user-visible fields for internal diagnostics,
  URLs and credential markers. B13 allows the fixture URL from its prompt.
  JSON rates are fractions.
- **reply_count** counts nonempty `reply` events. **annotation_count** is the
  largest number of distinct valid items in a single replacement frame.
  Both counts appear in JSON and in the Oracle column for B13–B15.
  Each item needs a distinct ID and geometry in 0–1000. Boxes and circles
  need positive area, lines and arrows need different endpoints, and callouts
  need text and a point or rectangle anchor. B15 asks for different colors and
  an arrow, but the pass threshold allows any two supported shapes.

## Inspecting the fixture independently

```sh
python3 -B scripts/live-bench/bench_site.py
# In a second shell, after interacting with http://127.0.0.1:18888/
curl -fsS http://127.0.0.1:18888/oracle
curl -fsS -X POST http://127.0.0.1:18888/oracle/reset
```

Reload the page after reset. Each rendered document carries a generation so
late beacons from a previous run are ignored. Click records contain path, exact
`event.target` identifier, viewport coordinates and Unix milliseconds.
`POST /oracle/interrupt` accepts a JSON `ts` in the same units. The oracle
classifies events by occurrence time, including those delivered out of order.
A page load caused by a pre-interrupt click is not a new input.
