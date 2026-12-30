package live

import (
	"context"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type gatedKind string

const (
	gatedCandidate gatedKind = "candidate"
	gatedOpen      gatedKind = "open"
	gatedAudio     gatedKind = "audio"
	gatedClose     gatedKind = "close"
	gatedReject    gatedKind = "reject"
	gatedControl   gatedKind = "control"
)

type gatedInput struct {
	Kind        gatedKind
	UtteranceID string
	SegmentID   uint64
	PCM         []byte
	EndSample   uint64
	Event       contract.LiveClientEvent
	Speaker     *speakerCommand
}

const gateSamples = 16000 * 5 / 2

// Offsets are samples, exclusive at the right edge. Only Run touches the ring.
// Output owns its bytes even after the microphone wraps the ring again.
type pcmRing struct {
	data       [2 * gateSamples]byte
	first, end uint64
}

func (r *pcmRing) append(pcm []byte) {
	r.end += uint64(len(pcm) / 2)
	if r.end-r.first > gateSamples {
		r.first = r.end - gateSamples
	}
	if len(pcm) > len(r.data) {
		pcm = pcm[len(pcm)-len(r.data):]
	}
	i := 2 * ((r.end - uint64(len(pcm)/2)) % gateSamples)
	n := copy(r.data[i:], pcm)
	copy(r.data[:], pcm[n:])
}

func (r *pcmRing) slice(start, end uint64) ([]byte, bool) {
	if start < r.first || start > end || end > r.end {
		return nil, false
	}
	pcm := make([]byte, 2*(end-start))
	n := copy(pcm, r.data[2*(start%gateSamples):])
	copy(pcm[n:], r.data[:])
	return pcm, true
}

// Reuse the listener's account lock, enrollment protocol and C5 presentation.
// No transcript or unverified microphone frame goes to the realtime consumer.
type speechGate struct {
	listener
	ring             pcmRing
	segment, through uint64
	phase            gatedKind
	blocked          bool // enrollment requested but unavailable or disconnected
	send             func(gatedInput)
}

func newSpeechGate(s *session) *speechGate {
	return &speechGate{listener: listener{session: s, gateMode: true}}
}

func (g *speechGate) Run(ctx context.Context, in <-chan input, out chan<- gatedInput) {
	ctx, cancel := context.WithCancel(ctx)
	defer close(out)
	defer cancel()
	g.send = func(ev gatedInput) {
		select {
		case out <- ev:
		case <-ctx.Done():
		}
	}
	g.connect(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.retry:
			g.connect(ctx)
		case <-g.finalWait:
			g.stop()
		case ev, ok := <-g.results:
			if !ok {
				g.reject()
				g.blocked = g.blocked || g.enrolling
				g.resetRing()
				g.disconnected()
				continue
			}
			switch ev.Type {
			case "capabilities":
				g.backoff = 0
				g.speakerResult(ctx, ev)
			case "state":
				state := "off"
				if g.recording {
					state = "listening"
				}
				g.state(state, ev.ASRAvailable)
			case "speaker_enrolled":
				if g.enrolling {
					g.speakerResult(ctx, ev)
					g.ring.first = g.ring.end
				}
			case "speech_gate":
				g.speech(ev)
			}
		case msg, ok := <-in:
			if !ok {
				return
			}
			if msg.pcm != nil {
				g.audio(msg.pcm)
				continue
			}
			g.control(ctx, msg.event)
			g.send(gatedInput{Kind: gatedControl, UtteranceID: msg.event.UtteranceID, Event: msg.event, Speaker: msg.speaker})
		}
	}
}

func (g *speechGate) audio(pcm []byte) {
	if !g.recording || g.client == nil || g.loadFailed || g.blocked || g.finalWait != nil || len(pcm) == 0 || len(pcm)%2 != 0 {
		return
	}
	if g.enrolling {
		// Account for calibration samples without retaining them for replay.
		g.ring.end += uint64(len(pcm) / 2)
		g.ring.first = g.ring.end
	} else {
		g.ring.append(pcm)
	}
	g.client.send(input{pcm: pcm})
}

func (g *speechGate) resetRing() {
	g.segment, g.phase = 0, ""
	g.ring.first, g.ring.end = 0, 0
}

func (g *speechGate) stop() {
	g.reject()
	g.reset()
	g.resetRing()
	g.blocked = false
	g.state("off", nil)
}

func (g *speechGate) control(ctx context.Context, ev contract.LiveClientEvent) {
	switch ev.Type {
	case "audio_start":
		if ev.SampleRate != 0 && ev.SampleRate != 16000 {
			g.stop()
			g.state("unavailable", new(false))
			return
		}
		g.reject()
		g.resetRing()
		ev.SampleRate = 16000
		g.start(ctx, ev)
		return
	case "audio_stop", "audio_commit":
		if ev.UtteranceID != "" && ev.UtteranceID != g.stream.UtteranceID {
			return
		}
		if ev.Type == "audio_stop" {
			g.stop()
		} else {
			g.commit()
		}
		return
	case "reset", "interrupt":
		if ev.Type == "reset" || g.stream.Mode == "single" {
			g.stop()
		}
		return
	case "speaker_enroll_start", "voiceprint_enroll":
		ev.Type = "voiceprint_enroll"
	case "speaker_enroll_cancel":
		g.blocked = false
		if !g.enrolling {
			return
		}
		ev.Type, ev.Enabled = "voiceprint_toggle", new(false)
	case "speaker_set_enabled", "voiceprint_toggle":
		ev.Type = "voiceprint_toggle"
	case "speaker_clear", "voiceprint_clear":
		ev.Type = "voiceprint_clear"
	default:
		return
	}
	// Commands and PCM share one ordered ASR writer. Disallow delayed
	// approvals from before this change, including calibration pre-roll.
	g.reject()
	g.ring.first = g.ring.end
	g.voiceprintControl(ctx, ev)
	g.blocked = ev.Type == "voiceprint_enroll" && !g.enrolling
}

func (g *speechGate) event(kind gatedKind) gatedInput {
	return gatedInput{Kind: kind, UtteranceID: g.stream.UtteranceID, SegmentID: g.segment}
}

func (g *speechGate) reject() {
	if g.phase != "" {
		g.send(g.event(gatedReject))
		g.phase = ""
	}
}

func (g *speechGate) speech(ev asrResult) {
	if !g.recording || g.enrolling || g.blocked || g.loadFailed ||
		ev.UtteranceID != g.stream.UtteranceID || ev.SegmentID == 0 {
		return
	}
	if ev.State == "candidate" {
		if ev.SegmentID <= g.segment || ev.StartSample < g.ring.first || ev.StartSample > g.ring.end {
			return
		}
		g.reject()
		g.segment, g.through = ev.SegmentID, ev.StartSample
		g.phase = gatedCandidate
		g.send(g.event(gatedCandidate))
		return
	}
	if ev.SegmentID != g.segment || g.phase == "" {
		return
	}
	end := ev.ThroughSample
	switch ev.State {
	case "open":
		if g.phase != gatedCandidate || ev.StartSample != g.through || end <= g.through ||
			g.voiceprint.Enabled && (!g.speakerAvailable || len(g.voiceprint.Embedding) == 0) {
			g.reject()
			return
		}
	case "advance", "closed":
		if g.phase != gatedOpen {
			g.reject()
			return
		}
		if ev.State == "closed" {
			end = ev.EndSample
		}
	case "rejected":
		g.reject()
		g.finishSegment()
		return
	default:
		return
	}
	pcm, ok := g.ring.slice(g.through, end)
	if !ok {
		// Never substitute a clipped suffix or another segment on overrun.
		g.reject()
		return
	}
	if ev.State == "open" {
		g.phase = gatedOpen
		g.send(g.event(gatedOpen))
	}
	if len(pcm) != 0 {
		audio := g.event(gatedAudio)
		audio.PCM = pcm
		g.send(audio)
		g.through = end
		g.ring.first = end // Future segments cannot replay an approved range.
	}
	if ev.State == "closed" {
		closeEvent := g.event(gatedClose)
		closeEvent.EndSample = end
		g.send(closeEvent)
		g.phase = ""
		g.finishSegment()
	}
}

func (g *speechGate) finishSegment() {
	if g.stream.Mode == "single" {
		g.recording, g.finalWait = false, nil
		g.state("off", nil)
	} else {
		g.state("listening", nil)
	}
}
