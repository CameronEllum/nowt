package platform

import (
	"encoding/binary"
	"math"
	"strings"
)

const (
	DefaultNotifySoundVolume = 50
	DefaultNotifySoundStyle  = "still"

	SoundStyleStill  = "still"
	SoundStyleSettle = "settle"
	SoundStyleTap    = "tap"

	notifySampleRate   = 44100
	maxNotifyAmplitude = 0.24
)

// NotifySoundStyles lists the calming sound presets selectable via /sound.
var NotifySoundStyles = []string{SoundStyleStill, SoundStyleSettle, SoundStyleTap}

// ClampNotifyVolume bounds a percentage volume to [0, 100].
func ClampNotifyVolume(vol int) int {
	if vol < 0 {
		return 0
	}
	if vol > 100 {
		return 100
	}
	return vol
}

// IsValidNotifySoundStyle reports whether s names a supported chime style.
func IsValidNotifySoundStyle(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SoundStyleStill, SoundStyleSettle, SoundStyleTap:
		return true
	}
	return false
}

// NormalizeNotifySoundStyle canonicalizes s to a supported style, defaulting to "still".
func NormalizeNotifySoundStyle(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SoundStyleSettle:
		return SoundStyleSettle
	case SoundStyleTap:
		return SoundStyleTap
	default:
		return SoundStyleStill
	}
}

func buildSoftChimeWAV(ok bool) []byte {
	return buildNotifyChimeWAV(DefaultNotifySoundStyle, DefaultNotifySoundVolume)
}

func buildSoftChimeWAVWithVolume(ok bool, volume int) []byte {
	return buildNotifyChimeWAV(DefaultNotifySoundStyle, volume)
}

// buildNotifyChimeWAV synthesizes a calm, non-rising 16-bit mono PCM WAV notification
// for the given style ("still", "settle", or "tap") scaled to volume (0..100).
// It leads with an inaudible 180ms low-level wake pre-roll (~-82 dBFS) so sleeping
// audio endpoints un-mute cleanly before the chime starts.
func buildNotifyChimeWAV(style string, volume int) []byte {
	const preRollSec = 0.18
	style = NormalizeNotifySoundStyle(style)
	vol := ClampNotifyVolume(volume)
	amp := maxNotifyAmplitude * (float64(vol) / 100.0)

	var bodyDur float64
	switch style {
	case SoundStyleSettle:
		bodyDur = 0.42
	case SoundStyleTap:
		bodyDur = 0.16
	default: // SoundStyleStill
		bodyDur = 0.40
	}
	durSec := preRollSec + bodyDur
	nSamples := int(notifySampleRate * durSec)
	dataBytes := nSamples * 2
	buf := make([]byte, 44+dataBytes)

	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataBytes))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], notifySampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], notifySampleRate*2)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataBytes))

	for i := 0; i < nSamples; i++ {
		t := float64(i) / float64(notifySampleRate)
		var pcm float64
		if vol > 0 {
			if t < preRollSec {
				// Inaudible ~-82 dBFS wake signal with smooth 15ms onset.
				wakeAtt := 1.0
				if t < 0.015 {
					wakeAtt = 0.5 * (1 - math.Cos(math.Pi*t/0.015))
				}
				pcm = wakeAtt * 2.5 * math.Sin(2*math.Pi*40.0*t)
			} else {
				bt := t - preRollSec
				var sample float64
				switch style {
				case SoundStyleSettle:
					// Gentle high-to-low closure cadence: E4 (329.63 Hz) -> C4 (261.63 Hz).
					if bt < 0.165 {
						env := softEnvelope(bt, 0.026, 0.080)
						if bt > 0.125 {
							env *= 0.5 * (1 + math.Cos(math.Pi*(bt-0.125)/0.040))
						}
						sample += env * math.Sin(2*math.Pi*329.63*bt)
					}
					if bt >= 0.120 {
						t2 := bt - 0.120
						env := softEnvelope(t2, 0.026, 0.115)
						sample += env * math.Sin(2*math.Pi*261.63*t2)
					}
				case SoundStyleTap:
					// Brief damped wooden knock: A3 (220 Hz) + soft rapidly decaying octave warmth.
					env := softEnvelope(bt, 0.012, 0.038)
					harm := 0.28 * math.Exp(-bt/0.016) * math.Sin(2*math.Pi*440.00*bt)
					sample = env * (math.Sin(2*math.Pi*220.00*bt) + harm)
				default: // SoundStyleStill
					// Single settled tone: D4 (293.66 Hz) with whisper-soft octave sheen.
					env := softEnvelope(bt, 0.032, 0.130)
					harm := 0.10 * math.Exp(-bt/0.050) * math.Sin(2*math.Pi*587.33*bt)
					sample = env * (math.Sin(2*math.Pi*293.66*bt) + harm)
				}
				fadeDur := 0.035
				if style == SoundStyleTap {
					fadeDur = 0.020
				}
				if rem := durSec - t; rem < fadeDur {
					if rem < 0 {
						rem = 0
					}
					sample *= 0.5 * (1 - math.Cos(math.Pi*rem/fadeDur))
				}
				pcm = sample * amp * 32767.0
			}
		}

		if pcm > 32767 {
			pcm = 32767
		} else if pcm < -32768 {
			pcm = -32768
		}
		binary.LittleEndian.PutUint16(buf[44+i*2:44+i*2+2], uint16(int16(math.Round(pcm))))
	}
	return buf
}

func softEnvelope(t, attack, tau float64) float64 {
	if t <= 0 {
		return 0
	}
	att := 1.0
	if t < attack {
		att = 0.5 * (1 - math.Cos(math.Pi*t/attack))
	}
	return att * math.Exp(-t/tau)
}
