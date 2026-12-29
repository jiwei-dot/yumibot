const sampleRate = 16000
const chunkSize = 640 // 40 ms

interface Capture {
  onReady: () => void
  onStop: (commit: boolean) => void
  onAudio: (data: ArrayBuffer) => void
  onLevel: (level: number) => void
  onError: (message: string) => void
}

// Both continuous and push-to-talk stream every sample. Only the server decides speech boundaries.
export function pcmCapture(rate: number, events: Pick<Capture, "onStop" | "onAudio" | "onLevel">) {
  let phase = 0, sum = 0, used = 0, meter = 0, level = 0
  let chunk = new Int16Array(chunkSize)

  function emit(value: number) {
    chunk[used++] = Math.max(-32768, Math.min(32767, Math.round(value * 32768)))
    if (used === chunkSize) {
      events.onAudio(chunk.buffer)
      chunk = new Int16Array(chunkSize)
      used = 0
    }
  }

  function finish(commit: boolean) {
    if (phase) emit(sum / phase)
    if (used) events.onAudio(chunk.slice(0, used).buffer)
    phase = sum = used = meter = level = 0
    events.onLevel(0)
    events.onStop(commit)
  }

  function push(samples: Float32Array) {
    if (!samples.length) return
    let energy = 0
    for (const value of samples) {
      energy += value * value
      // Average each output interval, splitting samples at fractional boundaries (e.g. 44.1 kHz).
      let remaining = sampleRate
      while (remaining > 0) {
        const weight = Math.min(remaining, rate - phase)
        sum += value * weight
        remaining -= weight
        phase += weight
        if (phase === rate) {
          emit(sum / rate)
          phase = sum = 0
        }
      }
    }
    const target = Math.min(1, Math.sqrt(energy / samples.length) * 10)
    level += (target - level) * (target > level ? 0.6 : 0.18)
    meter += samples.length
    if (meter >= rate / 12) {
      events.onLevel(level < 0.005 ? 0 : level)
      meter = 0
    }
  }
  return { push, finish }
}

const worklet = `
class Microphone extends AudioWorkletProcessor {
  process(inputs) {
    const mono = inputs[0][0]
    if (mono) this.port.postMessage(mono)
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
        audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1 },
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
      source.connect(node)
      node.connect(context.destination) // Both processors leave the output silent.
      if (enabled) events.onReady()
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
      if (enabled === value || closed) return
      enabled = value
      stream?.getTracks().forEach(track => { track.enabled = value })
      if (!node) return
      if (value) events.onReady()
      else capture?.finish(commit)
    },
  }
}

interface Recognition {
  lang: string
  continuous: boolean
  interimResults: boolean
  onstart: () => void
  onspeechstart: () => void
  onresult: (e: { resultIndex: number; results: SpeechRecognitionResultList }) => void
  onerror: (e: { error: string }) => void
  onend: () => void
  start(): void
  stop(): void
  abort(): void
}

export function browserRecognition(events: Pick<Capture, "onReady" | "onError"> & {
  onSpeechStart: () => void
  onSpeechEnd: () => void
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
      recognition.onstart = () => { if (current === recognition && enabled) events.onReady() }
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
    if (enabled && value) return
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
