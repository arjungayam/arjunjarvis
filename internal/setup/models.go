package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// remoteFile is one download with what we know about it in advance, so a
// truncated or swapped file is caught before it's used.
type remoteFile struct {
	Name   string // shown in progress
	URL    string
	Size   int64  // exact byte count; 0 = unknown
	SHA256 string // hex; "" = not checked
}

var (
	whisperFile = remoteFile{
		Name:   "speech recognition model",
		URL:    "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small.en.bin",
		Size:   487614201,
		SHA256: "c6138d6d58ecc8322097e0f987c32f1be8bb0a18532a3f88f734d1bbf9c41e5d",
	}
	kokoroFile = remoteFile{
		Name: "voice model",
		URL:  "https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/kokoro-multi-lang-v1_0.tar.bz2",
		Size: 349906910,
	}
)

// kokoroNeeded are the files speech.NewKokoro opens; their presence means
// the extraction finished.
var kokoroNeeded = []string{"model.onnx", "voices.bin", "tokens.txt", "lexicon-us-en.txt", "lexicon-gb-en.txt", "espeak-ng-data", "dict"}

func modelsReady(p Paths) bool {
	if st, err := os.Stat(p.WhisperModel); err != nil || st.Size() != whisperFile.Size {
		return false
	}
	return kokoroReady(p.KokoroDir)
}

func kokoroReady(dir string) bool {
	for _, f := range kokoroNeeded {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return false
		}
	}
	return true
}

func downloadModels(ctx context.Context, p Paths, progress Progress) error {
	if progress == nil {
		progress = func(string, int64, int64) {}
	}
	client := &http.Client{Timeout: 0} // big files; ctx bounds the time

	if st, err := os.Stat(p.WhisperModel); err != nil || st.Size() != whisperFile.Size {
		if err := os.MkdirAll(filepath.Dir(p.WhisperModel), 0o755); err != nil {
			return err
		}
		if err := download(ctx, client, whisperFile, p.WhisperModel, progress); err != nil {
			return fmt.Errorf("%s: %w", whisperFile.Name, err)
		}
	}

	if !kokoroReady(p.KokoroDir) {
		parent := filepath.Dir(p.KokoroDir)
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return err
		}
		archive := filepath.Join(parent, "kokoro-multi-lang-v1_0.tar.bz2")
		if err := download(ctx, client, kokoroFile, archive, progress); err != nil {
			return fmt.Errorf("%s: %w", kokoroFile.Name, err)
		}
		progress("unpacking "+kokoroFile.Name, 0, -1)
		if err := extractKokoro(ctx, archive, p.KokoroDir); err != nil {
			return fmt.Errorf("unpack %s: %w", kokoroFile.Name, err)
		}
		os.Remove(archive)
	}
	return nil
}

// extractKokoro unpacks into a temp directory next to dest and renames it
// into place, so a half-extracted model is never mistaken for a ready one.
// The int8 model is skipped: it's unused (fp32 measured ~3x faster on Apple
// Silicon) and would only take space.
func extractKokoro(ctx context.Context, archive, dest string) error {
	parent := filepath.Dir(dest)
	tmp, err := os.MkdirTemp(parent, ".unpack-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	cmd := exec.CommandContext(ctx, "/usr/bin/tar", "-xjf", archive, "-C", tmp, "--exclude", "*.int8.onnx")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	src := filepath.Join(tmp, filepath.Base(dest))
	if !kokoroReady(src) {
		return errors.New("archive is missing model files")
	}
	os.RemoveAll(dest)
	return os.Rename(src, dest)
}

// download fetches f to dest via dest+".part", resuming a previous partial
// download with a Range request, then verifies size and checksum and renames
// it into place.
func download(ctx context.Context, client *http.Client, f remoteFile, dest string, progress Progress) error {
	if progress == nil {
		progress = func(string, int64, int64) {}
	}
	part := dest + ".part"
	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	if f.Size > 0 && have > f.Size {
		os.Remove(part)
		have = 0
	}

	if f.Size == 0 || have < f.Size {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
		if err != nil {
			return err
		}
		if have > 0 {
			req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()

		flags := os.O_CREATE | os.O_WRONLY
		switch {
		case resp.StatusCode == http.StatusPartialContent && have > 0:
			flags |= os.O_APPEND
		case resp.StatusCode == http.StatusOK:
			flags |= os.O_TRUNC // server ignored the range: start over
			have = 0
		case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && f.Size > 0 && have == f.Size:
			// Already complete.
		default:
			return fmt.Errorf("download failed: %s", resp.Status)
		}

		if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
			total := f.Size
			if total == 0 && resp.ContentLength > 0 {
				total = have + resp.ContentLength
			}
			if total == 0 {
				total = -1
			}
			out, err := os.OpenFile(part, flags, 0o644)
			if err != nil {
				return err
			}
			w := &progressWriter{w: out, name: f.Name, done: have, total: total, report: progress}
			progress(f.Name, have, total)
			_, copyErr := io.Copy(w, resp.Body)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr // .part stays for the next attempt to resume
			}
			if closeErr != nil {
				return closeErr
			}
			progress(f.Name, w.done, total)
		}
	}

	if err := verify(part, f); err != nil {
		os.Remove(part) // corrupt: next attempt starts clean
		return err
	}
	return os.Rename(part, dest)
}

func verify(path string, f remoteFile) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if f.Size > 0 && st.Size() != f.Size {
		return fmt.Errorf("incomplete download: %d of %d bytes", st.Size(), f.Size)
	}
	if f.SHA256 == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != f.SHA256 {
		return fmt.Errorf("checksum mismatch (got %s)", got)
	}
	return nil
}

// progressWriter reports at most ~5 times a second.
type progressWriter struct {
	w           io.Writer
	name        string
	done, total int64
	report      Progress
	last        time.Time
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.done += int64(n)
	if now := time.Now(); now.Sub(p.last) > 200*time.Millisecond {
		p.last = now
		p.report(p.name, p.done, p.total)
	}
	return n, err
}
