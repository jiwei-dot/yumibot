# YumiBot 本地流式语音识别

服务通过 Python 3.12、NumPy 和 sherpa-onnx 在 CPU 上运行。启动时加载一次 Zipformer，每条 WebSocket 连接使用独立的识别流和可选的 Silero 语音活动检测器（VAD）。无需 API Key，音频只在内存中处理，服务不记录音频或转写内容。接口没有鉴权，仅供同一网络命名空间内的网关调用，请勿对外转发。

## 本机试跑

在仓库根目录执行。以下示例复用本机已有的 Python 包和中英双语 Zipformer 模型。

```bash
export PYTHONPATH=/tmp/p0-asr/site
export ASR_MODEL_DIR=/tmp/p0-asr/sherpa-onnx-streaming-zipformer-bilingual-zh-en-2023-02-20
python3 -B services/asr/server.py
```

在另一个终端执行 `curl -fsS http://127.0.0.1:8095/health`。模型加载成功后返回 HTTP 200 和包含 `status`、`model_dir`、`active_sessions`、`max_sessions` 的 JSON。按 Ctrl+C 或发送 SIGTERM 可关闭连接并退出。

## 协议

连接 `ws://127.0.0.1:8095/ws/asr`。达到并发上限时，升级请求返回 HTTP 503。

- 发送二进制消息，内容为单声道、有符号、小端 PCM16，默认 16000 Hz，无 WAV 文件头。建议每次发送 20–100 ms，每条完整消息最多 1 MiB。
- **免提常开**使用 `{"type":"audio_start","mode":"continuous","utterance_id":"mic1","sample_rate":16000}`。只需启动一次，随后持续发送 PCM。省略 ID 或使用空 ID 时默认连续识别，也可以直接发送 PCM。输入采样率须为 8000–48000 Hz 的整数，省略时为 16000。`start` 与 `audio_start` 等价。
- 文本变化时返回 `{"type":"transcript","utterance_id":"mic1","text":"你好","final":false}`。客户端用最新结果替换临时文本。自动断句或达到单句时长上限时返回 `{"type":"transcript","utterance_id":"mic1","text":"你好","final":true}`，随后在同一连接和 ID 下自动开始下一句。
- 发送 `{"type":"audio_commit","utterance_id":"mic1"}` 可主动提交当前语句。服务补 0.4 秒静音完成解码，全程未通过 VAD 时直接返回空结果。`commit` 与 `audio_commit` 等价。连续模式下提交后仍可发送 PCM。
- 明确提交空语句、检测到语音但解码为空或过滤掉语气词时，返回 `{"type":"transcript","utterance_id":"mic1","text":"","final":true,"empty":true}`。连续模式下空闲噪声不会周期性产生空结果。
- 单句录音使用 `{"type":"start","mode":"single","utterance_id":"u1"}`。有非空 ID 且省略模式时兼容单句录音。
- 网关收到浏览器的 `audio_stop` 后停止转发 PCM，并向识别服务发送 `{"type":"reset","utterance_id":"mic1"}`，丢弃缓存并清除 ID，不产生最终结果。打断和提交都保留输入采样率。

### 本地语音检测

将兼容 sherpa-onnx 的 `silero_vad.onnx` 放在 Zipformer 模型目录下并重启服务即可自动启用。**仅 16000 Hz 输入启用检测**，其他采样率直接交给 Zipformer。模型缺失或设置 `ASR_VAD_MODEL=off` 时也直接识别。

Silero 在单个 CPU 线程上按 32 ms 窗口检测，最短语音为 0.096 秒，最短静音为 0.35 秒。检测到语音时，服务一起送入此前最多 384 ms 的音频，保留词首。语音结束后用静音推进自动断句。连续模式下每约 2 秒清理一次持续被拒绝的噪声和检测状态，期间无需创建 Zipformer 识别流。自首个语音窗口起，按实际收到的 PCM 样本计时，包括后续噪声，默认最长 12 秒强制断句。网络停顿和解码补零不计入音频时长。

INFO 日志只包含服务生成的随机 `session_id`、模式、音频与语音时长、检测窗口数、字符数、是否为空、结束原因和解码耗时。结束原因为 `endpoint`、`max_len`、`commit`、`vad_rejected` 或 `filler_filtered`。网关使用随机 `trace_id` 关联输入与执行统计，设置 `LIVE_METRICS_LOG` 可选写入 JSONL。两端均不记录原文、客户端语句 ID 或音频。

仅含标点的最终结果按空结果处理。检测到的语音累计不足 0.8 秒时，单独的“嗯、呃、啊、哦、唉、um、uh”也按空结果处理，保留“停”等单字命令。未启用检测时按输入音频时长判断。VAD 只能判断音频是否像人声，电视对白、远处交谈或歌曲中的人声仍可能通过，无法判断说话者身份或指令意图。

### 语句 ID 与迟到的消息

以上控制消息都可带 `utterance_id`，须为最多 128 个字符的字符串，否则服务以 WebSocket 状态码 1008 关闭连接。空字符串等同于省略。建议每次启动录音时指定新的非空 ID，服务会在该录音流的所有临时和最终结果中原样返回它。

带非空 ID 的提交和重置只作用于同 ID 的语句。未开始、已重置或 ID 不匹配时，服务忽略这些消息，不影响当前识别流。单句模式只返回一次最终结果，之后忽略在途音频和重复提交，下一句请重新发送 `start` 或 `audio_start`。

省略 ID 的提交和重置作用于当前语句。未指定 ID 的识别流仍可直接发送 PCM，结果省略 ID，自动断句或提交后可继续发送 PCM。此模式无法区分迟到的提交和新语句的提交。

## systemd 用户服务与模型切换

示例使用 `/usr/bin/python3` 和 `~/agent-sandbox`。请按实际路径调整 [用户服务模板](../../deploy/yumibot-asr.service.example) 的 `WorkingDirectory`。若依赖已安装在该解释器的用户目录，可跳过安装步骤。以下命令沿用试跑时的 `ASR_MODEL_DIR`，将模型复制到持久目录。

```bash
mkdir -p ~/.local/share/yumibot/asr ~/.config/systemd/user ~/.config/yumibot
/usr/bin/python3 -m pip install --target "$HOME/.local/share/yumibot/asr-site" numpy sherpa-onnx
cp "$ASR_MODEL_DIR"/{tokens.txt,encoder*.onnx,decoder*.onnx,joiner*.onnx} ~/.local/share/yumibot/asr/
if test -f "$ASR_MODEL_DIR/silero_vad.onnx"; then
    cp "$ASR_MODEL_DIR/silero_vad.onnx" ~/.local/share/yumibot/asr/
fi
cp deploy/yumibot-asr.service.example ~/.config/systemd/user/yumibot-asr.service
systemctl --user daemon-reload
systemctl --user enable --now yumibot-asr.service
```

可在 `~/.config/yumibot/asr.env` 每行写一个 `变量名=值`，修改后执行 `systemctl --user restart yumibot-asr.service`，再检查 `/health`。直接运行时使用同名环境变量。

| 变量 | 默认值 | 用途 |
| --- | --- | --- |
| `ASR_MODEL_DIR` | `~/.local/share/yumibot/asr` | 模型目录，在 systemd 环境文件中填写绝对路径 |
| `ASR_VAD_MODEL` | `$ASR_MODEL_DIR/silero_vad.onnx` | 可指定其他模型文件路径，填 `off` 或文件不存在时关闭检测 |
| `ASR_VAD_THRESHOLD` | `0.45` | 语音概率阈值，须大于 0 且小于 1。提高阈值可能漏掉较轻的语音 |
| `ASR_VAD_MIN_SPEECH_DURATION` | `0.096` | 确认语音起点的最短语音秒数 |
| `ASR_VAD_MIN_SILENCE_DURATION` | `0.35` | 判断语音结束的最短静音秒数 |
| `ASR_MAX_SPEECH_SECONDS` | `12.0` | 独立于 Zipformer 的活动段时长上限（秒） |
| `ASR_LISTEN_HOST` / `ASR_LISTEN_PORT` | `127.0.0.1` / `8095` | 只接受回环 IP 地址 |
| `ASR_NUM_THREADS` / `ASR_MAX_CONCURRENT` | `2` / `8` | ONNX 推理线程数和连接上限。所有连接共享一个工作线程，串行调用识别器 |
| `ASR_RULE1_MIN_TRAILING_SILENCE` | `2.4` | 允许空文本的尾部静音秒数 |
| `ASR_RULE2_MIN_TRAILING_SILENCE` | `0.7` | 已有识别结果时的尾部静音秒数 |
| `ASR_RULE3_MIN_UTTERANCE_LENGTH` | `12.0` | 单句时长上限（秒） |

切换模型时将 `ASR_MODEL_DIR` 指向一套兼容 sherpa-onnx `OnlineRecognizer.from_transducer` 的流式模型。目录须包含 `tokens.txt` 和 `encoder*.onnx`、`decoder*.onnx`、`joiner*.onnx`。每个组件独立优先选择 `*.int8.onnx`，同等条件下按文件名排序取第一个。请将不同版本分目录存放。SenseVoice、X-ASR 等模型若采用离线或其他架构，需要另行适配识别器和流处理逻辑，仅更换路径无法使用。

## 验证

普通测试通过注入识别器和检测器运行，无需模型文件。设置 `ASR_MODEL_DIR`（或优先使用 `ASR_SMOKE_MODEL_DIR`）并提供测试录音后，真实模型测试通过 WebSocket 发送双语 Zipformer 包中的 `test_wavs/1.wav` 和静音，检查语句 ID、主动提交、自动断句、重复提交去重和空结果。若测试目录含 `silero_vad.onnx`，还会验证 1.5 秒高斯噪声（标准差 0.04）只返回一次空结果，并检查连续 30 秒噪声不产生转写、同一连接内两次正常音量的录音各自断句，以及测试包内 16 kHz 单声道 PCM16 录音衰减 12 dB 后仍能识别。较弱的录音可能在句中停顿处断句，测试会合并检查“ALWAYS”和“意思”。

```bash
python3 -B -m unittest discover -s services/asr -p 'test_*.py' -v
ASR_SMOKE_MODEL_DIR="$ASR_MODEL_DIR" python3 -B -m unittest discover -s services/asr -p 'test_*.py' -v
```
