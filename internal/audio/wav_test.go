package audio

import (
	"encoding/binary"
	"testing"
)

func TestEncodeWAV(t *testing.T) {
	samples := []int16{0, 1, -1, 32767, -32768}
	b := EncodeWAV(samples, 16000)

	if len(b) != 44+len(samples)*2 {
		t.Fatalf("len = %d", len(b))
	}
	le := binary.LittleEndian
	checks := []struct {
		name string
		got  any
		want any
	}{
		{"RIFF", string(b[0:4]), "RIFF"},
		{"riff size", le.Uint32(b[4:8]), uint32(36 + 10)},
		{"WAVE", string(b[8:12]), "WAVE"},
		{"fmt ", string(b[12:16]), "fmt "},
		{"fmt size", le.Uint32(b[16:20]), uint32(16)},
		{"format", le.Uint16(b[20:22]), uint16(1)},
		{"channels", le.Uint16(b[22:24]), uint16(1)},
		{"rate", le.Uint32(b[24:28]), uint32(16000)},
		{"byte rate", le.Uint32(b[28:32]), uint32(32000)},
		{"block align", le.Uint16(b[32:34]), uint16(2)},
		{"bits", le.Uint16(b[34:36]), uint16(16)},
		{"data", string(b[36:40]), "data"},
		{"data size", le.Uint32(b[40:44]), uint32(10)},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	for i, s := range samples {
		if got := int16(le.Uint16(b[44+2*i:])); got != s {
			t.Errorf("sample %d = %d, want %d", i, got, s)
		}
	}
}

func TestEncodeWAVEmpty(t *testing.T) {
	if b := EncodeWAV(nil, 16000); len(b) != 44 || binary.LittleEndian.Uint32(b[40:]) != 0 {
		t.Fatalf("empty wav malformed: %d bytes", len(b))
	}
}
