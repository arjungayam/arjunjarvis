// Package audio captures microphone input, segments it into utterances with
// an energy-based voice activity detector, and encodes WAV for whisper.
package audio

import (
	"bytes"
	"encoding/binary"
)

// EncodeWAV wraps 16-bit mono PCM in a canonical 44-byte RIFF/WAVE header.
func EncodeWAV(samples []int16, sampleRate int) []byte {
	const (
		channels      = 1
		bitsPerSample = 16
		headerSize    = 44
	)
	dataSize := len(samples) * 2
	blockAlign := channels * bitsPerSample / 8

	buf := bytes.NewBuffer(make([]byte, 0, headerSize+dataSize))
	w := func(v any) { _ = binary.Write(buf, binary.LittleEndian, v) } // bytes.Buffer writes never fail

	buf.WriteString("RIFF")
	w(uint32(36 + dataSize)) // file size minus the 8 bytes above
	buf.WriteString("WAVE")

	buf.WriteString("fmt ")
	w(uint32(16)) // fmt chunk size for PCM
	w(uint16(1))  // audio format: PCM
	w(uint16(channels))
	w(uint32(sampleRate))
	w(uint32(sampleRate * blockAlign)) // byte rate
	w(uint16(blockAlign))
	w(uint16(bitsPerSample))

	buf.WriteString("data")
	w(uint32(dataSize))
	w(samples)
	return buf.Bytes()
}
