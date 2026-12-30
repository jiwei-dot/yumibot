# YumiBot 本地流式语音识别

服务通过 Python 3.12、NumPy 和 sherpa-onnx 在 CPU 上运行。Zipformer 提供实时字幕，可选的 SenseVoiceSmall INT8 对每句音频重新识别并生成最终结果。模型在启动时各加载一次，每条 WebSocket 连接使用独立的识别流和可选的 Silero 语音活动检测器（VAD）。无需 API Key。默认只在内存中处理音频和转写内容。接口没有鉴权，仅供同一网络命名空间内的网关调用，请勿对外转发。

## 本机试跑

在仓库根目录执行。以下示例复用本机已有的 Python 包和中英双语 Zipformer 模型。

```bash
export PYTHONPATH=/tmp/p0-asr/site
export ASR_MODEL_DIR=/tmp/p0-asr/sherpa-onnx-streaming-zipformer-bilingual-zh-en-2023-02-20
python3 -B services/asr/server.py
```

在另一个终端执行 `curl -fsS http://127.0.0.1:8095/health`。模型加载成功后返回 HTTP 200 和包含 `status`、`model_dir`、`active_sessions`、`max_sessions`、`sense_voice_enabled`、`speaker_enabled`、`streaming_partials`、`min_rms_dbfs` 的 JSON。`streaming_partials` 表示实际是否启用了 Zipformer 临时字幕。按 Ctrl+C 或发送 SIGTERM 可关闭连接并退出。

## 协议

连接 `ws://127.0.0.1:8095/ws/asr`。达到并发上限时，升级请求返回 HTTP 503。网关在升级请求中带上 `X-ASR-Capabilities: 1`，连接成功后服务先发送 `{"type":"capabilities","speaker_available":true}`，其中布尔值表示声纹模型是否可用。旧客户端省略该请求头时，服务不会主动发送此消息。

- 发送二进制消息，内容为单声道、有符号、小端 PCM16，默认 16000 Hz，无 WAV 文件头。建议每次发送 20–100 ms，每条完整消息最多 1 MiB。
- **免提常开**使用 `{"type":"audio_start","mode":"continuous","utterance_id":"mic1","sample_rate":16000}`。只需启动一次，随后持续发送 PCM。省略 ID 或使用空 ID 时默认连续识别，也可以直接发送 PCM。输入采样率须为 8000–48000 Hz 的整数，省略时为 16000。`start` 与 `audio_start` 等价。
- 默认在临时文本变化时返回 `{"type":"transcript","utterance_id":"mic1","text":"你好","final":false}`。客户端用最新结果替换临时文本。自动断句或达到单句时长上限时返回 `{"type":"transcript","utterance_id":"mic1","text":"你好","final":true}`，随后在同一连接和 ID 下自动开始下一句。
- 发送 `{"type":"audio_commit","utterance_id":"mic1"}` 可主动提交当前语句。启用 Zipformer 时，服务为其补 0.4 秒静音完成解码，离线识别和调试录音只使用实际收到的音频。全程未通过 VAD 时直接返回空结果。`commit` 与 `audio_commit` 等价。连续模式下提交后仍可发送 PCM。
- 明确提交空语句、检测到语音但解码为空或过滤掉语气词时，返回 `{"type":"transcript","utterance_id":"mic1","text":"","final":true,"empty":true}`。连续模式下空闲噪声不会周期性产生空结果。
- 单句录音使用 `{"type":"start","mode":"single","utterance_id":"u1"}`。有非空 ID 且省略模式时兼容单句录音。
- 网关收到浏览器的 `audio_stop` 后停止转发 PCM，并向识别服务发送 `{"type":"reset","utterance_id":"mic1"}`，丢弃缓存并清除 ID，不产生最终结果。打断和提交都保留输入采样率。

### 账号声纹锁

将 3D-Speaker ERes2Net 的 `3dspeaker_speech_eres2net_base_sv_zh-cn_3dspeaker_16k.onnx` 放在 `$ASR_MODEL_DIR/../speaker/`，也可用 `ASR_SPEAKER_MODEL` 指定文件。重启后检查 `/health` 的 `speaker_enabled`。模型缺失或设为 `off` 时该值为 `false`，未启用声纹锁的账号仍可正常识别。模型使用本机 CPU 的两个线程，无需 API Key。

以下消息只在网关与 ASR 的回环连接上传输。

- 发送 `{"type":"enroll_speaker"}` 后自然说一句约 3 秒的话。下一段语音仅用于注册，不输出字幕或桌面指令。通过能量门限的语音至少需要 1.2 秒。过短时返回 `{"type":"speaker_enrolled","ok":false,"reason":"too_short"}`，可重新发起注册。为避免误执行注册语句的尾音，服务丢弃注册结束后的在途音频，网关在成功或失败后都用 `set_speaker` 同步当前设置以恢复监听。
- 成功时 `speaker_enrolled` 消息包含 `ok:true`、`speech_ms` 和 `embedding`（512 维、L2 归一化的 float32 数组）。网关按账号在 SQLite 保存向量、开关及更新时间，重连时在发送音频前恢复设置。清除声纹会删除记录。浏览器只接收状态和提示，不接收向量。注册和锁定期间即使启用了调试录音也不保存音频或转写文本。
- `set_speaker` 携带 `enabled:true`、`embedding` 及可选的 `threshold`。省略阈值使用服务配置。发送 `{"type":"set_speaker","enabled":false}` 或空数组清除当前连接的参考向量。更换录音流或重置音频不会解除声纹锁。
- 锁定期间不发送临时字幕。断句后先检查能量，再提取声纹。语音达到 1500 ms 时，余弦相似度须达到 `ASR_SPEAKER_THRESHOLD`（默认 0.32）。更短的语音使用 `max(0.20, threshold - 0.08)`（默认 0.24）。低于阈值时跳过 SenseVoice，返回空的最终结果，连续模式继续监听。日志仅增加 `reason=speaker_rejected` 和保留三位小数的 `speaker_cos`，不记录向量或文本。提取失败时记录 `reason=speaker_error` 并拦截该段语音。
- 声纹相似度可能误判，不能防止录音回放。此过滤仅覆盖本机 ASR 的音频输入，不影响文字输入。

### 两阶段识别

把兼容 sherpa-onnx 的 SenseVoiceSmall 模型和配套的 `tokens.txt` 放在 Zipformer 目录的同级目录 `sense-voice/`，也可以设置 `ASR_SENSE_VOICE_DIR`。优先使用 `model.int8.onnx`，其次使用 `model.onnx`。重启后检查 `/health` 中的 `sense_voice_enabled`。文件缺失或设置为 `off` 时，临时和最终结果都来自 Zipformer。

默认由 Zipformer 输出实时字幕。断句时，独立的工作线程将原始音频交给 SenseVoice，自动检测语言并启用逆文本规范化。服务按连接内的语句顺序发送结果，处理上一句的同时可以接收下一句音频。单句离线解码异常时沿用 Zipformer 结果。SenseVoice 输出会去掉语言、情绪等标签，只对 GitHub、Chrome、Excel、PDF 和 B站做大小写及空格整理。两种模型对中英混说的识别结果可能不同。

四核主机可在环境文件中设置以下两项，让 SenseVoice 使用四个推理线程，并省去 Zipformer 的加载和解码开销。

```ini
ASR_STREAMING_PARTIALS=false
ASR_FINAL_NUM_THREADS=4
```

此时 Silero 每次检测到语音起点都会发送一次 `{"type":"vad","speech":true,"utterance_id":"mic1"}`。服务直接缓存音频，断句后按原协议发送最终结果，离线解码异常时返回空结果。没有启用 Silero 的输入不会产生 `vad` 消息，仅由主动提交或时长上限触发断句。若未加载 SenseVoice，服务仍启用 Zipformer，提供临时和最终结果。

### 静音与非语音事件

每次调用 SenseVoice 前，服务对缓存的原始音频计算均方根电平（dBFS）和归一化峰值（PCM16 绝对值除以 32768）。任一指标低于阈值就跳过离线推理，返回空结果并记录 `reason=silence_rejected`、`final_ms=0`。默认阈值为 −55 dBFS 和 0.002。即使 Silero 误判为语音，峰值仅为 1–3 的 PCM16 音频也会被拦截。

解码后，服务先检查原始文本以及模型返回的语言和事件标签。若出现 `<|NOSPEECH|>`、`<|BGM|>`、`<|Noise|>`、`<|Applause|>` 或 `<|Laughter|>` 且没有 `<|Speech|>`，返回空结果并记录 `reason=nonspeech_event`。两种拦截都不会回退到 Zipformer 的字幕。正常语音中的“Okay.”会保留。

### 本地语音检测

将兼容 sherpa-onnx 的 `silero_vad.onnx` 放在 Zipformer 模型目录下并重启服务即可自动启用。**仅 16000 Hz 输入启用检测**，其他采样率、缺少检测模型或设置 `ASR_VAD_MODEL=off` 时跳过检测，仍可使用两阶段识别。

Silero 在单个 CPU 线程上按 32 ms 窗口检测，最短语音为 0.096 秒。检测到语音时，服务一起送入此前最多 384 ms 的音频，保留词首。Silero 检测到足够的尾部静音（默认 0.60 秒）时立即断句，无需再等待 Zipformer 静音规则。Zipformer 自身的断句、主动提交和最长时限也可以触发最终识别。连续模式下每约 2 秒统计一次空闲噪声，期间无需创建 Zipformer 识别流。自首个语音窗口起，按实际收到的 PCM 样本计时，默认最长 12 秒强制断句。离线缓存同样限制为 12 秒，达到上限时优先舍弃句首预留音频。网络停顿和解码补零不计入音频时长。

INFO 日志只包含服务生成的随机 `session_id`、模式、音频与语音时长、检测窗口数、字符数、是否为空、结束原因、最终识别引擎 `engine`、Zipformer 累计耗时 `decode_ms` 和离线识别耗时 `final_ms`。结束原因为 `silence`、`endpoint`、`max_len`、`commit`、`vad_rejected`、`silence_rejected`、`nonspeech_event` 或 `filler_filtered`。服务日志不会输出原文、客户端语句 ID 或音频。网关使用随机 `trace_id` 关联输入与执行统计，设置 `LIVE_METRICS_LOG` 可选写入 JSONL。

仅含标点的最终结果按空结果处理。检测到的语音累计不足 0.8 秒时，单独的“嗯、呃、啊、哦、唉、um、uh”也按空结果处理，保留“停”等单字命令。未启用检测时按输入音频时长判断。VAD 只能判断音频是否像人声，电视对白、远处交谈或歌曲中的人声仍可能通过，无法判断说话者身份或指令意图。

### 本机调试录音（默认关闭）

仅在获准保存音频的本地开发环境中设置 `ASR_DEBUG_DIR`，例如 `ASR_DEBUG_DIR="$HOME/.local/state/yumibot/asr-debug" python3 -B services/asr/server.py`。服务首次写入时以 `0700` 创建目录，已有目录若允许其他用户或组访问则跳过写入。请使用专用目录。

非空结果、通过 Silero 的语音段以及因静音或非语音事件被拦截的音频均会保存一对 `<时间戳>_<序号>.wav`（16 kHz 单声道 PCM16）和同名 JSON。**这些文件包含原始音频及识别文本**，另含纳秒时间戳、模式、结束原因、音频及语音时长、解码耗时和空结果标记。默认保留最新 30 对，文件总大小达到 10 MB 时也会优先删除最旧的文件对。磁盘写入失败不会中断识别。调试结束后清空或移除该环境变量并重启，已保存的文件需自行删除。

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
| `ASR_SENSE_VOICE_DIR` | `$ASR_MODEL_DIR/../sense-voice` | 离线模型目录，填 `off` 关闭 |
| `ASR_SPEAKER_MODEL` | `$ASR_MODEL_DIR/../speaker/3dspeaker_speech_eres2net_base_sv_zh-cn_3dspeaker_16k.onnx` | 可指定本地声纹模型，填 `off` 关闭 |
| `ASR_SPEAKER_THRESHOLD` | `0.32` | 余弦相似度阈值，范围为 0–1 |
| `ASR_STREAMING_PARTIALS` | `true` | 设为 `false` 且已加载 SenseVoice 时关闭 Zipformer |
| `ASR_MIN_RMS_DBFS` | `-55.0` | SenseVoice 解码前的最低均方根电平，须为不大于 0 的有限数 |
| `ASR_MIN_PEAK` | `0.002` | SenseVoice 解码前的最低归一化峰值，范围为 0–1 |
| `ASR_FINAL_NUM_THREADS` | `max(2, ASR_NUM_THREADS)` | SenseVoice CPU 推理线程数 |
| `ASR_DEBUG_DIR` | 空 | 仅限本地开发，指定私有录音目录后启用 |
| `ASR_DEBUG_MAX_FILES` | `30` | 调试文件对数上限，须为正整数 |
| `ASR_VAD_MODEL` | `$ASR_MODEL_DIR/silero_vad.onnx` | 可指定其他模型文件路径，填 `off` 或文件不存在时关闭检测 |
| `ASR_VAD_THRESHOLD` | `0.45` | 语音概率阈值，须大于 0 且小于 1。提高阈值可能漏掉较轻的语音 |
| `ASR_VAD_MIN_SPEECH_DURATION` | `0.096` | 确认语音起点的最短语音秒数 |
| `ASR_SILENCE_ENDPOINT_SECONDS` | `0.60` | Silero 尾部静音秒数，未设置时兼容旧变量 `ASR_VAD_MIN_SILENCE_DURATION` |
| `ASR_MAX_SPEECH_SECONDS` | `12.0` | 独立于 Zipformer 的活动段时长上限（秒） |
| `ASR_LISTEN_HOST` / `ASR_LISTEN_PORT` | `127.0.0.1` / `8095` | 只接受回环 IP 地址 |
| `ASR_NUM_THREADS` / `ASR_MAX_CONCURRENT` | `2` / `8` | ONNX 推理线程数和连接上限。所有连接共享一个流式工作线程和一个离线工作线程 |
| `ASR_RULE1_MIN_TRAILING_SILENCE` | `2.4` | 允许空文本的尾部静音秒数 |
| `ASR_RULE2_MIN_TRAILING_SILENCE` | `0.7` | 已有识别结果时的尾部静音秒数 |
| `ASR_RULE3_MIN_UTTERANCE_LENGTH` | `12.0` | 单句时长上限（秒） |

切换模型时将 `ASR_MODEL_DIR` 指向一套兼容 sherpa-onnx `OnlineRecognizer.from_transducer` 的流式模型。目录须包含 `tokens.txt` 和 `encoder*.onnx`、`decoder*.onnx`、`joiner*.onnx`。每个组件独立优先选择 `*.int8.onnx`，同等条件下按文件名排序取第一个。请将不同版本分目录存放。离线模型使用单独的 `ASR_SENSE_VOICE_DIR`。

## 验证

普通测试通过注入识别器和检测器运行，无需模型文件。发现声纹模型后会使用双语测试包 `1.wav` 的前后两段分别注册和验证同一说话人，再用 `0.wav` 验证其他说话人被拦截。设置 `ASR_MODEL_DIR`（或优先使用 `ASR_SMOKE_MODEL_DIR`）并提供测试录音后，真实模型测试通过 WebSocket 发送双语 Zipformer 包中的 `test_wavs/1.wav` 和静音，检查语句 ID、主动提交、自动断句、重复提交去重和空结果。若测试目录含 `silero_vad.onnx`，还会验证 1.5 秒高斯噪声（标准差 0.04）只返回一次空结果，并检查连续 30 秒噪声不产生转写、同一连接内两次正常音量的录音各自断句，以及测试包内 16 kHz 单声道 PCM16 录音衰减 12 dB 后仍能识别。较弱的录音可能在句中停顿处断句，Zipformer 测试会合并检查“ALWAYS”和“意思”。发现 SenseVoice 后，另用 `1.wav` 检查实时字幕、离线最终结果和实际使用的引擎。若同时有 Silero 和 SenseVoice，还会关闭 Zipformer，在同一连接中依次发送原录音与调整至 −30 dBFS 的录音，检查每句的语音起点和最终结果。

```bash
python3 -B -m unittest discover -s services/asr -p 'test_*.py' -v
ASR_SMOKE_MODEL_DIR="$ASR_MODEL_DIR" python3 -B -m unittest discover -s services/asr -p 'test_*.py' -v
```
