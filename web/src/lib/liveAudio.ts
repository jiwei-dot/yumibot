const sampleRate = 16000
const chunkSize = 640 // 40 ms

interface Capture {
  onSpeechStart: () => void
  onSpeechEnd: () => void
  onAudio: (data: ArrayBuffer) => void
  onLevel: (level: number) => void
  onError: (message: string) => void
}

// Keep fractional sample time between callbacks (in particular at 44.1 kHz).
export function pcmCapture(rate: number, events: Capture) {
  let phase = 0, sum = 0, count = 0, used = 0
  let chunk = new Int16Array(chunkSize)
  // Retain the 240 ms lead-in while confirming up to 110 ms of onset.
  const history = new Int16Array(sampleRate * 0.36)
  let write = 0, buffered = 0
  let noiseFloor = 0.008
  let speaking = false, voiced = 0, quiet = 0, meter = 0, level = 0

  function emit(sample: number) {
    chunk[used++] = sample
    if (used === chunk.length) {
      events.onAudio(chunk.buffer)
      chunk = new Int16Array(chunkSize)
      used = 0
    }
  }

  function finish(commit: boolean) {
    if (speaking && commit && voiced * 1000 >= rate * 180) {
      if (used) events.onAudio(chunk.slice(0, used).buffer)
      events.onSpeechEnd()
    }
    speaking = false
    phase = sum = count = used = quiet = meter = level = 0
    voiced = write = buffered = 0
    events.onLevel(0)
  }

  function push(samples: Float32Array) {
    let energy = 0
    for (const value of samples) energy += value * value
    const rms = Math.sqrt(energy / samples.length)
    const target = Math.min(1, rms * 10)
    level += (target - level) * (target > level ? 0.6 : 0.18)
    meter += samples.length
    if (meter >= rate / 12) {
      events.onLevel(level < 0.005 ? 0 : level)
      meter = 0
    }
    const startThreshold = Math.max(0.024, noiseFloor * 3)
    const keepThreshold = Math.max(0.015, noiseFloor * 1.9)
    if (rms > (speaking ? keepThreshold : startThreshold)) {
      if (!voiced) buffered = Math.min(buffered, sampleRate * 0.24)
      quiet = 0
      voiced += samples.length
      if (!speaking && voiced * 1000 >= rate * 110) {
        speaking = true
        events.onSpeechStart()
        // Flush the ring chronologically before any samples from the triggering block.
        while (buffered > 0) {
          emit(history[(write + history.length - buffered) % history.length])
          buffered--
        }
      }
    } else if (speaking) {
      quiet += samples.length
    } else {
      voiced = 0
      // Learn only from idle blocks. Follow a quieter room quickly and rising noise slowly.
      const seconds = rms < noiseFloor ? 0.08 : 0.6
      noiseFloor += (rms - noiseFloor) * (1 - Math.exp(-samples.length / (rate * seconds)))
    }

    for (const value of samples) {
      sum += value
      count++
      phase += sampleRate
      if (phase < rate) continue
      phase -= rate
      const pcm = Math.max(-32768, Math.min(32767, Math.round(sum / count * 32768)))
      sum = count = 0
      if (speaking) emit(pcm)
      else {
        history[write] = pcm
        write = (write + 1) % history.length
        buffered = Math.min(history.length, buffered + 1)
      }
    }
    const silenceMs = voiced < rate * 0.9 ? 340 : 580
    if (quiet * 1000 >= rate * silenceMs) finish(true)
  }
  return { push, finish }
}

// Batch four render quanta for low-latency RMS detection without a message per quantum.
const worklet = `
class Microphone extends AudioWorkletProcessor {
  constructor() { super(); this.samples = new Float32Array(512); this.used = 0 }
  process(inputs) {
    const mono = inputs[0][0]
    if (mono) for (const sample of mono) {
      this.samples[this.used++] = sample
      if (this.used === this.samples.length) {
        this.port.postMessage(this.samples)
        this.used = 0
      }
    }
    return true
  }
}
registerProcessor("microphone", Microphone)`

async function processor(context: AudioContext, push: (samples: Float32Array) => void) {
  if (context.audioWorklet && window.AudioWorkletNode) {
    let url: string | undefined
    try {
      url = URL.createObjectURL(new Blob([worklet], { type: "text/javascript" }))
      await context.audioWorklet.addModule(url)
      const node = new window.AudioWorkletNode(context, "microphone")
      node.port.onmessage = event => push(event.data)
      return node
    } catch {
      // Some browsers expose AudioWorklet but disallow blob modules.
    } finally {
      if (url) URL.revokeObjectURL(url)
    }
  }
  const node = context.createScriptProcessor(512, 1, 1)
  node.onaudioprocess = event => push(event.inputBuffer.getChannelData(0))
  return node
}

export function microphone(events: Capture, suppress: () => boolean) {
  let stream: MediaStream | undefined
  let context: AudioContext | undefined
  let source: MediaStreamAudioSourceNode | undefined
  let node: AudioWorkletNode | ScriptProcessorNode | undefined
  let capture: ReturnType<typeof pcmCapture> | undefined
  let enabled = true, closed = false

  function disconnect() {
    node?.disconnect()
    if (node && "port" in node) node.port.close()
    else if (node) node.onaudioprocess = null
  }

  function stop() {
    if (closed) return
    closed = true
    stream?.getTracks().forEach(track => track.stop())
    source?.disconnect()
    disconnect()
    void context?.close()
  }

  async function start() {
    if (!window.AudioContext || !window.navigator.mediaDevices?.getUserMedia) {
      events.onError("Microphone unavailable")
      return
    }
    try {
      context = new window.AudioContext()
      if (context.state === "suspended") await context.resume()
      if (closed) return
      stream = await window.navigator.mediaDevices.getUserMedia({
        audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: false, channelCount: 1 },
      })
      if (closed) {
        stream.getTracks().forEach(track => track.stop())
        return
      }
      stream.getTracks().forEach(track => { track.enabled = enabled })
      capture = pcmCapture(context.sampleRate, events)
      source = context.createMediaStreamSource(stream)
      node = await processor(context, samples => {
        if (enabled && !closed && !suppress()) capture?.push(samples)
      })
      if (closed) return disconnect()
      if (context.createBiquadFilter) {
        const high = context.createBiquadFilter()
        high.type = "highpass"
        high.frequency.value = 180
        const low = context.createBiquadFilter()
        low.type = "lowpass"
        low.frequency.value = 3800
        source.connect(high).connect(low).connect(node)
      } else {
        source.connect(node)
      }
      node.connect(context.destination) // Both processors leave the output silent.
    } catch (error) {
      if (closed) return
      stop()
      events.onError((error as Error).name === "NotAllowedError" ? "Microphone access denied" : "Microphone unavailable")
    }
  }
  queueMicrotask(() => { if (!closed) void start() })
  return {
    stop,
    setEnabled(value: boolean, commit = false) {
      enabled = value
      stream?.getTracks().forEach(track => { track.enabled = value })
      if (!value) capture?.finish(commit)
    },
  }
}

interface Recognition {
  lang: string
  continuous: boolean
  interimResults: boolean
  onspeechstart: () => void
  onresult: (e: { resultIndex: number; results: SpeechRecognitionResultList }) => void
  onerror: (e: { error: string }) => void
  onend: () => void
  start(): void
  stop(): void
  abort(): void
}

export function browserRecognition(events: Pick<Capture, "onSpeechStart" | "onSpeechEnd" | "onError"> & {
  onText: (text: string, final: boolean) => void
}) {
  const api = window as Window & { SpeechRecognition?: new () => Recognition; webkitSpeechRecognition?: new () => Recognition }
  let current: Recognition | undefined
  let restart: number | undefined
  let enabled = false, speaking = false

  function listen() {
    const Constructor = api.SpeechRecognition ?? api.webkitSpeechRecognition
    if (!Constructor) {
      events.onError("Speech recognition unavailable")
      return
    }
    try {
      const recognition = current = new Constructor()
      recognition.lang = "zh-CN"
      recognition.continuous = recognition.interimResults = true
      const speechStart = () => {
        if (current !== recognition || !enabled || speaking) return
        speaking = true
        events.onSpeechStart()
      }
      recognition.onspeechstart = speechStart
      recognition.onresult = ({ resultIndex, results }) => {
        if (current !== recognition) return
        let interim = "", final = ""
        for (let i = resultIndex; i < results.length; i++) {
          const result = results[i]
          if (result.isFinal) final += result[0].transcript
          else interim += result[0].transcript
        }
        // Continuous recognizers may omit speechstart after the first command.
        if (interim) speechStart()
        if (final.trim()) events.onText(final.trim(), true)
        if (interim && enabled) events.onText(interim, false)
        if (!interim && final.trim()) {
          speaking = false
          events.onSpeechEnd()
        }
      }
      recognition.onerror = ({ error }) => {
        if (current !== recognition || error === "no-speech" || error === "aborted") return
        enabled = false
        events.onError(error === "not-allowed" ? "Microphone access denied" : "Speech recognition unavailable")
      }
      recognition.onend = () => {
        if (current !== recognition) return
        current = undefined
        speaking = false
        events.onSpeechEnd()
        if (enabled) restart = window.setTimeout(listen, 250)
      }
      recognition.start()
    } catch {
      enabled = false
      events.onError("Speech recognition unavailable")
    }
  }

  function setEnabled(value: boolean, commit = false) {
    enabled = value
    window.clearTimeout(restart)
    if (current && commit && !value) {
      current.stop() // Allow the final push-to-talk result to arrive.
      return
    }
    const previous = current
    current = undefined
    speaking = false
    previous?.abort()
    if (enabled) listen()
  }
  return { setEnabled, get speaking() { return speaking } }
}

export function speak(text: string, ended: () => void) {
  const synth = window.speechSynthesis
  if (!synth || !window.SpeechSynthesisUtterance) return false
  const utterance = new window.SpeechSynthesisUtterance(text)
  utterance.lang = /[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}]/u.test(text) ? "zh-CN" : "en-US"
  const voices = synth.getVoices?.() ?? []
  utterance.voice = voices.find(v => v.lang === utterance.lang) ??
    voices.find(v => v.lang.startsWith(utterance.lang.slice(0, 2))) ?? null
  utterance.onend = utterance.onerror = ended
  synth.speak(utterance)
  return true
}

export function cancelSpeech() {
  window.speechSynthesis?.cancel()
}
