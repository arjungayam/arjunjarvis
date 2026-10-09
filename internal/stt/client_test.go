package stt

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTranscribe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference" {
			t.Errorf("path = %s", r.URL.Path)
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(f)
		if hdr.Filename != "utterance.wav" || string(b) != "RIFFfake" {
			t.Errorf("file = %s %q", hdr.Filename, b)
		}
		if r.FormValue("response_format") != "json" {
			t.Errorf("response_format = %q", r.FormValue("response_format"))
		}
		io.WriteString(w, `{"text":" Jarvis, open Chrome.\n"}`)
	}))
	defer srv.Close()

	got, err := NewClient(srv.URL).Transcribe(context.Background(), []byte("RIFFfake"))
	if err != nil || got != "Jarvis, open Chrome." {
		t.Fatalf("got %q, %v", got, err)
	}
}
