# Yumi Live Bench

Run from the module root on a local Docker host. Each attempt gets a fresh
`yumibot-sandbox:latest` container, Chrome profile and Live session. The Go
command embeds the Python site and drives the real Hub over a private loopback
WebSocket. Only the authenticated runner port is published, on a random host
loopback port. The site and its oracle stay on container loopback. The runner
removes the container on completion, failure, SIGINT or SIGTERM.

## Running

Use Go 1.26+, the Docker CLI and the current sandbox image. Build the image if
needed with `docker build -f docker/Dockerfile.sandbox -t yumibot-sandbox:latest .`.
B02–B10 and B13–B15 consume real model quota and send sandbox screenshots to the
configured providers. Start gatewayd with control on `127.0.0.1:9091`, proxy on
`127.0.0.1:9090` and providers available to user `live-bench` with role `user`.
Export its existing `GATEWAY_CONTROL_SECRET` in the invoking shell. The benchmark
does not change quota policy or pass this secret to Docker.

B11 needs the [ASR listener](../../services/asr/README.md) at
`ws://127.0.0.1:8095/ws/asr` and a short Mandarin mono 16 kHz PCM16 WAV.
Supply `--wav /path/to/clip.wav` or `LIVE_BENCH_WAV`. Otherwise the command looks
for the bilingual Zipformer package's `test_wavs/1.wav` in `ASR_MODEL_DIR`,
`ASR_SMOKE_MODEL_DIR`, `data/v3/asr/model`, `~/.local/share/yumibot/asr` and the
main checkout's model directory. Use the same clip across runs.

```sh
# Local desktop and ASR checks with no gateway credentials
env -u GATEWAY_CONTROL_SECRET go run ./scripts/live-bench --cases B01,B11,B12

# Smoke runs B01, B02, B03, B11 and B12
go run ./scripts/live-bench --profile smoke --json /tmp/yumi-smoke.json
go run ./scripts/live-bench --profile full --timeout 90s --json /tmp/yumi-full.json
go run ./scripts/live-bench --cases B04,B05,B08,B12
go run ./scripts/live-bench --cases B13,B14,B15 --json /tmp/yumi-desktop.json
```

`--cases` overrides the profile, deduplicates IDs and runs them in numeric order.
The default profile is smoke. Full runs B01–B15. The 90 s deadline covers all
turns in one case after desktop setup. Setup has a separate 30 s budget. A failed row makes the
command exit nonzero after it prints the Markdown scorecard and writes the
requested JSON. JSON includes page and input events, saved fields and the B11
transcript. Treat the report as test data. No retries or model substitutes
are used by the harness. The Hub retains its own provider fallback behavior.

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
| B11 | Commit an empty recording, receive an empty final and idle in under 1 s, stream real speech and require a Chinese final, then interrupt |
| B12 | Audit selected routine cases B01–B08 for completion, zero routine speech and zero leaked errors |
| B13 | Start on XFCE with no Chrome process. In one instruction, launch Chrome, visit `/weather`, enter 上海 in the city field and reach `/result?city=上海` before the first done notice. Chrome must be visible at the end |
| B14 | Summarize `/brief` with `voice_out: false`. Require a nonempty, unblocked `reply` mentioning the ship (海风号), Friday (周五, 星期五 or 礼拜五) and its launch (首航 or similar), zero `say` events and no clicks |
| B15 | Mark 重点一 and 重点二 on `/brief`. Require at least two distinct valid shapes together in one `canvas` event with mode `replace` and no clicks |

B12 reuses observations. Selecting B12 without any routine cases adds B01–B08,
including the paid vision cases. B12 contributes no extra attempt to overall
rates. The orders, board and mail routes are also available for interactive
experiments.

B13 starts only the fixture alongside the desktop. A direct visit to the result
URL cannot satisfy the ordered page and input checks. B14 and B15 keep the
brief open and reject DOM clicks, pointer presses and applied click or drag
HUD events, including actions outside the page.

## Metric definitions

- **Pass@1** is the fraction of attempts meeting the case oracle and expected
  terminal protocol. Ordinary turns require a done notice and idle. **SFP@1**
  is the fraction that also have zero routine speech and no detected error leaks.
  Confirmation speech in B09 is exempt. Setup errors and timeouts fail.
- **TTFA** measures time to the first applied-action HUD, excluding clear and
  highlight. **Goal** uses the browser timestamp of the last required DOM
  milestone. **Finished** uses receipt of the final idle or paused state.
  The clock starts with the first input and includes follow-ups. Browser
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
