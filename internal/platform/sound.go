package platform

import (
	"encoding/binary"
	"math"
)

const (
	DefaultNotifySoundVolume = 50

	notifySampleRate   = 44100
	maxNotifyAmplitude = 0.24
)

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

// buildSoftChimeWAV builds a default-volume subtle PCM chime WAV.
func buildSoftChimeWAV(ok bool) []byte {
	return buildSoftChimeWAVWithVolume(ok, DefaultNotifySoundVolume)
}

// buildSoftChimeWAVWithVolume synthesizes a warm, low-mid 16-bit mono PCM WAV chime
// scaled to volume (0..100). It leads with an inaudible 180ms low-level wake pre-roll
// (~-82 dBFS) so sleeping audio endpoints un-mute before the chime begins.
func buildSoftChimeWAVWithVolume(ok bool, volume int) []byte {
	const (
		preRollSec = 0.18
		durSec     = 0.56
	)
	vol := ClampNotifyVolume(volume)
	amp := maxNotifyAmplitude * (float64(vol) / 100.0)
	nSamples := int(notifySampleRate * durSec)
	dataBytes := nSamples * 2
	buf := make([]byte, 44+dataBytes)

	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataBytes))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(buf[20:22], 1)  // PCM format
	binary.LittleEndian.PutUint16(buf[22:24], 1)  // mono
	binary.LittleEndian.PutUint32(buf[24:28], notifySampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], notifySampleRate*2)
	binary.LittleEndian.PutUint16(buf[32:34], 2)  // block align
	binary.LittleEndian.PutUint16(buf[34:36], 16) // bits per sample
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataBytes))

	// Warm middle-octave tones (avoids shrill upper frequencies).
	f1, f2 := 261.63, 329.63 // C4 -> E4
	if !ok {
		f1, f2 = 220.00, 196.00 // A3 -> G3
	}

	note2Start := preRollSec + 0.110
	for i := 0; i < nSamples; i++ {
		t := float64(i) / float64(notifySampleRate)
		var pcm float64
		if vol > 0 {
			if t < preRollSec {
				// Inaudible ~-82 dBFS wake signal with smooth 15ms onset so DACs un-mute cleanly.
				wakeAtt := 1.0
				if t < 0.015 {
					wakeAtt = 0.5 * (1 - math.Cos(math.Pi*t/0.015))
				}
				pcm = wakeAtt * 2.5 * math.Sin(2*math.Pi*40.0*t)
			} else {
				var sample float64
				t1 := t - preRollSec
				if t1 < 0.160 {
					env := softEnvelope(t1, 0.022, 0.075)
					if t1 > 0.125 {
						env *= 0.5 * (1 + math.Cos(math.Pi*(t1-0.125)/0.035))
					}
					sample += env * math.Sin(2*math.Pi*f1*t1)
				}
				if t >= note2Start {
					t2 := t - note2Start
					env := softEnvelope(t2, 0.022, 0.105)
					sample += env * math.Sin(2*math.Pi*f2*t2)
				}
				if rem := durSec - t; rem < 0.025 {
					if rem < 0 {
						rem = 0
					}
					sample *= 0.5 * (1 - math.Cos(math.Pi*rem/0.025))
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
