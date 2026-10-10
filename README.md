# Jarvis

An always-on voice assistant for macOS, written in Go. It has no name to call it by: you start a sentence with "hey".

> "Hey, open Chrome on the left monitor."
> "Put Slack on the right half of my laptop."
> "Now make it full screen." *(no wake word needed in the 6 second follow-up window)*
> "Put it back."
> "Hey, turn it down a bit and skip this song."
> "Put Hacker News and The Verge side by side on the left monitor."
> "Go to my YouTube tab." / "Close this tab."

Speech is transcribed locally by whisper.cpp. Claude decides what to do using tool calling. Hammerspoon carries it out. Replies are spoken with Kokoro, a local neural voice.

```mermaid
flowchart LR
    mic[Microphone<br/>malgo / CoreAudio] -->|16 kHz PCM frames| vad[Energy VAD<br/>calibrate, preroll, hangover]
    vad -->|utterance WAV| whisper[whisper-server<br/>child process, model stays loaded]
    whisper -->|transcript| gate[Wake word gate<br/>+ hallucination filter]
    gate -->|command| brain[Claude tool loop<br/>raw HTTP]
    brain <-->|JSON actions| hs[Hammerspoon bridge<br/>localhost:8765]
    brain -->|one sentence| say[Kokoro neural TTS<br/>local, via sherpa-onnx]
    state[(state.Store)] -.gates.-> vad
    state -.renders.-> tray[Menu bar]
```

## Install the app

Download `Jarvis.dmg`, drag Jarvis into Applications, then **right-click → Open** the first time. The app is ad-hoc signed, not notarized, so a plain double-click is refused once. After that it opens normally and can start at login.

It needs an Apple Silicon Mac (M1 or newer) and macOS 14 or later. On first run, setup asks for:

- **An Anthropic API key.** Each user brings their own; it's stored in the macOS Keychain.
- **The speech models** (about 850 MB, downloaded once into `~/Library/Application Support/Jarvis/models`). Downloads resume if interrupted and are checked for size; the whisper model is also checked against its SHA-256.
- **Hammerspoon**, the free automation app that moves windows, clicks and types. Setup installs it into /Applications if it's missing. It adds two lines to `~/.hammerspoon/init.lua`, appending and never overwriting, and starts it.
- **Permissions:** Microphone for Jarvis; Accessibility and Screen & System Audio Recording for Hammerspoon.

The setup window opens by itself until everything is green, and Jarvis starts listening as soon as it is. Later, the menu bar icon has **Shortcuts…** and **Settings…** (voice, speed, wake word, spoken confirmations, echo cancellation, model, start at login). Saving settings restarts Jarvis in a couple of seconds. Logs go to `~/Library/Logs/Jarvis.log`.

### Shortcuts

A shortcut is a name, optional extra phrases, and what to do in plain words:

| Name | Also triggered by | What to do |
|---|---|---|
| work mode | start work | Put Slack and Messages side by side on the left monitor and set the volume to 20. |

Say "hey, work mode" and Claude carries it out with the same tools as any command, so a shortcut can do anything Jarvis can. Shortcuts are re-read for every command, so edits apply immediately. You can also make one by voice right after a command: "hey, save that as work mode". They're stored in `~/Library/Application Support/Jarvis/shortcuts.json`.

## Features

- **Local speech-to-text.** whisper.cpp runs as a supervised `whisper-server` subprocess, so the model loads once. A typical command transcribes in about 50 ms on Apple Silicon with `base.en`.
- **"Hey" as the wake word.** No name needed: start a sentence with "hey" ("Hey, mute"). Because "hey" is so common in conversation, it only counts as the first word. Set `JARVIS_WAKE_WORD=jarvis` (or any name) to have a name recognized anywhere in the sentence instead, including the misspellings Whisper produces ("Jervis", "Javis"). Saying just "Hey." plays a chime and opens the follow-up window.
- **Real split screen.** "Split screen Messages and Terminal on the left monitor" builds a native macOS Split View: both apps full screen in their own Space, not two floating windows. See [Split View](#split-view) for how that's automated.
- **Sees and uses the screen.** "Text Instinct saying hi", "make the first word bold", "what does the terminal on my left monitor say": Claude takes screenshots and clicks, types, presses keys and scrolls through Claude's computer toolset, routed through Hammerspoon. See [Screen control](#screen-control).
- **Talk over it.** If you start speaking while it's replying, it stops mid-sentence and listens (echo-aware barge-in, see [Concurrency](#concurrency-design)).
- **Modern local voice.** Kokoro-82M runs in-process through sherpa-onnx, loaded once at startup. A one-sentence reply synthesizes in about 0.3 s. `make voices` plays the options; `say` is the fallback.
- **One Claude round trip for most commands.** Claude sends the spoken reply (a `reply` tool call) in the same message as its actions. If they all succeed, that sentence is spoken immediately, skipping the usual second call.
- **Follow-up window.** For 6 seconds after a reply you can keep talking without saying "Jarvis".
- **Whisper hallucination filter.** Whisper sometimes outputs phrases like "Thank you." or "Thanks for watching!" for silence or noise. These are dropped.
- **Browsers fill the screen.** Opening a site, a browser, or a new browser window makes the window fill its screen instead of floating. Windows already in full screen or Split View are left alone, and so is Chrome's profile picker.
- **Multi-monitor aware.** Screens are numbered left to right by physical position. You can name a screen by number, `left`, `right`, `main`, `laptop`, `external`, or part of its name.
- **Context.** Every request includes the live display layout, the front windows and the last five commands with their results. That is what makes "put it back" work: Claude restores the previous frame that `move_window` returned.
- **Menu bar.** The icon shows the state: 🎙 listening, 👂 hearing, 💭 thinking, 🗣 speaking, ⏸ paused. The menu has toggles for pause, wake word and voice replies.
- **Text mode.** `jarvis -text` lets you type commands. It's useful for testing without a microphone.

## Setup

Requirements: macOS on Apple Silicon or Intel, Go 1.26+, Homebrew.

```sh
git clone https://github.com/arjunrebel/arjunjarvis && cd arjunjarvis

# 1. Hammerspoon (executes the actions)
brew install --cask hammerspoon
open -a Hammerspoon            # then grant Accessibility (see Permissions)
make hammerspoon               # links jarvis.lua, adds it to init.lua, creates ~/.jarvis_token
./hammerspoon/test.sh          # read-only smoke test; add --all to move windows around

# 2. whisper.cpp (speech to text) and Kokoro (voice)
brew install whisper-cpp
make whisper-model             # downloads ggml-base.en.bin (142 MB) to ~/models/whisper
make kokoro-model              # downloads Kokoro v1.0 (350 MB) to ~/models/kokoro
make voices                    # optional: hear the voices, then set JARVIS_VOICE

# 3. Configure
cp .env.example .env           # set ANTHROPIC_API_KEY and WHISPER_MODEL

# 4. Run
make text                      # type commands first, to check Claude + Hammerspoon
make run                       # voice mode with menu bar icon
```

### Permissions

| What | Where | Why |
|---|---|---|
| Hammerspoon → **Accessibility** | System Settings → Privacy & Security → Accessibility | Moving and resizing other apps' windows. **Restart Hammerspoon after granting it**: until then it can move windows but `list_windows` silently misses some |
| Hammerspoon → **Automation** (per browser) | Prompted the first time you list or switch tabs | Reading tab titles and URLs via AppleScript |
| Your terminal (Terminal, iTerm, Ghostty, …) → **Microphone** | Prompted on first `make run`, or Privacy & Security → Microphone | Mic capture. If you've denied it, Jarvis logs "still waiting for the microphone" and still shuts down cleanly on Ctrl+C |

### Configuration (`.env`)

Values in `.env` take precedence over the environment, so a globally exported `ANTHROPIC_API_KEY` meant for another tool can't leak in. Anything not in the file falls back to the environment, then the defaults below.

| Variable | Default | |
|---|---|---|
| `ANTHROPIC_API_KEY` | (required) | |
| `JARVIS_MODEL` | `claude-haiku-5-5` | Any Messages API model. Screen control needs a model with the computer toolset (Claude 5 models, Opus 4.8); on others, such as Haiku 4.5, it's left out |
| `JARVIS_EFFORT` | `low` | `output_config.effort` for Claude 5 models. `low` read screens as accurately as `medium` in testing, and faster |
| `JARVIS_TTS` | `kokoro` | `kokoro` (neural, local) or `say` (macOS voices) |
| `JARVIS_VOICE` | `af_heart` | Kokoro: `af_heart`, `af_bella`, `am_michael`, `bf_emma`, `bm_george`, … (a/b = American/British, f/m = female/male). With `say`: any voice from `say -v '?'` |
| `JARVIS_SPEED` | `1.1` | Kokoro speaking rate |
| `KOKORO_DIR` | `~/models/kokoro/kokoro-multi-lang-v1_0` | |
| `JARVIS_WAKE_WORD` | `hey` | `hey` counts only at the start of a sentence; a name such as `jarvis` counts anywhere |
| `JARVIS_SILENCE` | `600ms` | Pause that ends an utterance. Shorter is snappier; too short cuts you off |
| `JARVIS_ANNOUNCE` | `false` | Speak a confirmation after actions that worked. Off: it only talks to answer, ask, or report a problem |
| `JARVIS_BARGE_IN` | `true` | Talking over a reply stops it |
| `JARVIS_VOCAB` | empty | Extra words for speech recognition, comma separated (your open apps and browser are added automatically) |
| `WHISPER_SERVER_BIN` | `whisper-server` | Path to the binary if it isn't on `$PATH` |
| `WHISPER_MODEL` | (required for voice) | e.g. `~/models/whisper/ggml-base.en.bin` (use `small.en` for more accuracy) |
| `WHISPER_PORT` | `8178` | |
| `WHISPER_PROMPT` | empty | Optional initial prompt; see [Design notes](#design-notes) |
| `JARVIS_FOLLOWUP` | `6s` | How long after a reply the wake word is not needed |

Flags: `-text`, `-mute` (no spoken replies), `-notray` (voice mode without menu bar), `-v` (debug logs, including per-stage timings), `-say "text"` (speak and exit), `-voice name`, `-env path`.

## Building the app

```sh
brew install go whisper-cpp
make app     # build/Jarvis.app (~48 MB)
make dmg     # build/Jarvis.dmg (~17 MB)
```

`scripts/build-app.sh` assembles a self-contained bundle:

| Path | What |
|---|---|
| `Contents/MacOS/Jarvis` | the Go binary |
| `Contents/MacOS/whisper-server` | brew's whisper.cpp server |
| `Contents/MacOS/libggml-*.so` | ggml's Metal, BLAS and per-chip CPU backends |
| `Contents/Frameworks/` | sherpa-onnx, onnxruntime, libwhisper, libggml, libomp |
| `Contents/Resources/` | `hammerspoon/jarvis.lua`, the icon |

`scripts/bundle_dylibs.py` walks each binary's `otool -L` dependencies, copies every non-system library into Frameworks, and rewrites references to `@rpath/…` with an rpath relative to the file. The build then fails if any `/opt/homebrew` or `/Users/` reference remains.

ggml finds its backends at runtime, not by linking. It searches a directory compiled into libggml (brew's `Cellar/ggml/<version>/libexec`) before the executable's own directory. So the bundled copy has that string overwritten, at the same length, with a path that can't exist, and the backends next to whisper-server are always used. With `DYLD_PRINT_LIBRARIES=1`, every library the bundled whisper-server loads comes from inside the app.

The bundle is signed ad hoc: inner code first, then the app. Models aren't bundled; `internal/setup` downloads them on first run. A Developer ID and notarization would remove the right-click step.

## Concurrency design

Several things happen at once. The CoreAudio thread delivers samples every few milliseconds. Network calls and speech take seconds. The menu bar can toggle state at any moment. The design keeps each piece of mutable state owned by exactly one goroutine, and the shared parts go through one small synchronized type.

### Goroutines

```
 Mic.Run (CoreAudio thread)        Segment                     Run
 ──────────────────────────        ───────────────────────     ────────────────────────────
 PCM ──frames chan (buf 64)──────▶ VAD, gated by state ─utt──▶ whisper → wake gate →
 non-blocking send; drops          drains the mic constantly;  Claude tool loop → say
 frames rather than stall          discards while busy         (one command at a time)
                                         │                            │
                                         └──── state.Store ◀──────────┘ ◀── tray loop (clicks)
```

| Goroutine | Owns | Talks via |
|---|---|---|
| **CoreAudio callback** (`audio.Mic`) | the re-chunking buffer | non-blocking send on `frames` (buffered 64 ≈ 2 s) |
| **Segment** (`assistant.Segment`) | the `VAD` state machine | reads `frames`, sends on unbuffered `utterances` |
| **Run** (`assistant.Run`) | follow-up deadline, the brain's tool loop | reads `utterances` |
| **Tray loop** (`tray.menu.loop`) | all menu items | subscribes to `state.Store`, writes toggles to it |
| **whisper watchdog** | nothing | `whisper.Exited()` → error → whole group shuts down |
| **main** (locked OS thread) | Cocoa event loop | `systray.Run` |

### Key decisions

1. **The audio callback never blocks.** miniaudio calls us on a real-time thread, and blocking it causes glitches. The callback does a `select` with a `default` case. If the consumer falls behind, frames are dropped and counted (`Mic.Dropped`). Each frame is a fresh slice, because the VAD's preroll ring keeps references to frames.

2. **Segment and Run are separate goroutines.** `Run` blocks for seconds on whisper, Claude and `say`. If it read the mic directly, frames would pile up while it was busy, then it would process stale audio, possibly including Jarvis's own voice. `Segment` drains the mic continuously. While the state says *thinking* or *speaking*, it discards the frames and resets the VAD. That is how "don't record while thinking or speaking" is implemented: by gating at the point where frames are consumed, not by starting and stopping the device.

3. **The utterance channel is unbuffered.** Right before handing an utterance over, `Segment` moves the state `Hearing → Thinking`, which closes the gate. So at most one utterance is ever in flight, and commands are strictly serialized. "Open Chrome" and its spoken reply both finish before the next sentence is considered. The brain runs tool calls sequentially for the same reason, because window operations depend on each other.

4. **`state.Store` is the only shared mutable state.** It holds a mutex-guarded `Snapshot` value (mode plus three toggles). Readers get copies. Two details matter:
   - **Compare-and-set transitions.** `Segment` uses `CompareAndSetMode(Hearing, Thinking)`. A VAD event that arrives late can't overwrite a state that `Run` has already set, and if you pause mid-sentence the utterance is dropped.
   - **Latest-wins notification.** Each subscriber gets a channel with a buffer of 1. On every change the store empties the buffer and puts the newest snapshot in. Writers never block on a slow subscriber, and subscribers never work through a backlog of stale states. `TestConcurrentUpdates` runs this under `-race`.

5. **One menu goroutine, unidirectional flow.** A click updates the store, the store notifies the menu loop, and the menu loop renders. The menu never changes its own checkmarks directly, so it always shows the real state, no matter who changed it.

6. **Cancellation is a single tree.** `signal.NotifyContext` (Ctrl+C or SIGTERM) and the menu's Quit both cancel the same root context. `errgroup.WithContext` joins the pipeline goroutines: if any of them fails (for example whisper-server crashes), the group context is cancelled and the rest unwind. `whisper.Stop` is deferred, so the child process is cleaned up on every exit path.

7. **Barge-in with echo cancellation.** Mic and speaker share one macOS Voice Processing I/O unit (`audio.Duplex`, a small cgo file), the audio unit FaceTime uses. It knows what it is playing and subtracts it from the mic: measured on MacBook Pro speakers, the reply's echo in the mic dropped from ~690 RMS to ~35 (about 26 dB), so talking over a reply is heard as the user, not as the reply. Two details: the unit only initializes with one rate on both sides, so it runs at Kokoro's 24 kHz (the voice plays untouched) and the mic is downsampled to 16 kHz with a windowed-sinc filter; and it also cancels any other sound the Mac plays, so music no longer reaches whisper. `JARVIS_AEC=false` (or a failure to start) falls back to plain miniaudio capture and playback.
   While a reply plays, `Segment` runs a `BargeIn` detector instead of the VAD. The playback level is published through an `audio.Meter` (one atomic word). During the first ~0.45 s of each reply the detector learns the echo gain (mic level ÷ playback level, 75th percentile so one loud moment can't lock out interruption) and then fires when the mic stays 2.5× above the expected echo and above the speech threshold for 120 ms. With echo cancellation the learned gain is near zero, so it reduces to "the user is talking".
   - **Two goroutines are involved.** The reply runs on `Run`, and the detection happens on `Segment`. The cancel func for the current reply is shared under a mutex (`Assistant.Interrupt`).
   - **Ordering matters.** `Segment` first claims `Speaking → Hearing` with compare-and-set, and only then cancels the reply. In the other order, `Run` can see playback end and reset the state to `Listening` first, and the user's utterance is dropped. `TestBargeIn` caught exactly that race.
   - The last ~300 ms of mic audio seeds the new utterance, so the first word survives.
8. **Shutdown can't hang on CoreAudio.** Opening the mic can block indefinitely inside CoreAudio while macOS waits on the permission prompt. I found this while testing. Opening the device therefore happens on its own goroutine. If shutdown arrives first, the blocked cgo call is abandoned and the process exits normally.

9. **The child process is killed by process group.** whisper-server starts with `Setpgid`, and `Stop` sends SIGTERM to the whole group, then SIGKILL after 3 seconds. `sync.Once` makes `Stop` idempotent. Exactly one goroutine calls `cmd.Wait`, and it publishes the result by closing a channel, which other goroutines can safely select on. `stt.Start` also refuses to run if the port is already taken, instead of silently talking to a leftover server from a crashed run.

## Latency

Measured on an M-series MacBook with Haiku 4.5, after you stop talking:

| Stage | Time | Notes |
|---|---|---|
| End of speech detected | 0.6 s | `JARVIS_SILENCE`; was 0.8 s |
| whisper transcription | ~0.1 s | `small.en`, Metal, with a vocabulary prompt |
| Live context (screens + windows) | ~0.05 s | two bridge calls run concurrently |
| Claude | ~1.2–1.5 s | one round trip with the `reply` tool; was two (≈0.6 s more) |
| Kokoro synthesis | ~0.3 s | full-precision model; the int8 build was ~3× slower on Apple Silicon |

How the single round trip works: `reply` is a tool the brain handles itself and never forwards to Hammerspoon. Claude is told to call it in the same message as its actions, phrased as already done. When every action succeeds and none of the calls were lookups (`list_*`) whose results Claude still needs to read, that sentence is spoken right away. Anything else falls back to the normal loop, so a failure still gets an accurate reply. Just asking Claude in the prompt to write text alongside its tool calls wasn't enough: Haiku kept sending the actions on their own.

### Speech recognition

Benchmarked on 15 synthesized commands (5 phrases × 3 macOS voices) containing the names that cause trouble:

| Model | Avg latency | Correct | Typical misses |
|---|---|---|---|
| `base.en` | 59 ms | 6/15 | "open the link to an incoming", "first part if I un-my laptop", "two-comit tabs" |
| `small.en` | 95 ms | 9/15 | "comic tabs", "decimist", "and comment" |
| `large-v3-turbo` (q5) | 217 ms | 8/15 | "comment tabs", "Desmas", "and comment" |
| **`small.en` + vocabulary prompt** | ~100 ms | **11/15** | "open LinkedIn **and comment**" (vs "in Comet") ×3, "demos" ×1 |

A transcript counts as correct if every name and action survives ("messages *in* Terminal" counts; "comment tabs" doesn't).

The vocabulary prompt is built at startup from your default browser, the apps you have open, and `JARVIS_VOCAB`. The remaining "in Comet"/"and comment" confusion is acoustically almost identical, so the system prompt tells Claude about it, and Claude resolves it ("Opening LinkedIn in Comet.").

## Split View

macOS has no API for Split View, and `hs.window:setFullScreen` only makes a single full-screen window. `split_screen` drives the UI the way a person would:

1. Leave any existing full screen, move both windows to the target screen, and shrink the left window. **Window → Full Screen Tile** silently does nothing for a window that already fills the screen.
2. Press **Window → Full Screen Tile → Left of Screen** through the accessibility tree. `selectMenuItem` can't reach it, because the submenu isn't populated until it's opened.
3. macOS now shows a picker of thumbnails on the right half. The picker isn't in the accessibility tree at all. However, while it's up, the **CoreGraphics window list reports each candidate window's bounds as its thumbnail** (accessibility still reports the real frame). That gives a click target for the right window.
4. Wait until that thumbnail has held still across two polls. Clicking mid-animation misses, and the left window just takes the whole screen. Then click with a separate mouse-down and mouse-up, because the picker ignores instantaneous synthetic clicks.
5. Verify both windows are full screen. If any step fails, fall back to ordinary left and right halves.

This is also why plain tiling looked broken with **Stage Manager** on: Stage Manager only shows one "stage" at a time, so the second app was placed correctly but stayed hidden in the side strip. Native Split View bypasses Stage Manager.

## Screen control

On models that support it, every request also carries `{"type": "computer_toolset_20260801"}`, Claude's built-in screen-control toolset. Claude calls its members as ordinary `tool_use` blocks named after the action, tagged `"toolset_name": "computer"`:

```jsonc
{ "type": "tool_use", "id": "toolu_7", "name": "left_click", "toolset_name": "computer",
  "input": { "coordinate": [500, 700] } }
```

The brain forwards each one to the bridge's `computer` action and answers with a `tool_result` that echoes `toolset_name`. For `screenshot` and `zoom` the result content is an image instead of a string. A batch of screen actions stops at the first failure, and the remaining ones are answered with an error rather than run.

- **One display at a time.** The toolset assumes a single screen. The bridge shows Claude the screen with the focused window, and Claude can call `use_screen` ("left", "laptop", 2, ...) to look at another one. A `session` id per command keeps that choice, and the last screenshot's geometry, from leaking into the next command.
- **Coordinates.** Screenshots are JPEGs scaled to 1456 px on the long edge, so they're small and fast to send. Claude's pixel coordinates are mapped back to global points through the screenshot's screen frame, which also covers Retina scaling and monitors at negative x.
- **Mac keys.** Claude's key names are xdotool-style (`Return`, `ctrl+s`, `super+l`, `Page_Down`). The bridge maps them to Hammerspoon names, `super` to cmd, and translates Home/End to cmd+arrows, because on a Mac Home and End only scroll.
- **Settling.** A screenshot taken right after an input waits until 350 ms have passed, so Claude sees the result of its click rather than the frame before it.
- **Ending the command.** The `reply` fast path (one round trip) is never taken after a screen action, because the result has to be checked first. The prompt also tells Claude that calling `reply` ends the command, so it doesn't announce "typing it now" and stop. Since every step resends the screenshots so far, requests use top-level prompt caching.

- **No blind input.** After anything that changes the screen (opening or focusing an app, a tab, a window move), clicks and typing in the same message are refused with an error until Claude takes a screenshot. Otherwise "open TextEdit, cmd+n, type" types into whatever was in front before.
- **Speed.** The command arrives with a screenshot of the focused display, taken while the other context is fetched, so screen tasks don't spend a round trip just looking. The system prompt and tools are static and carry a cache breakpoint; the time, windows and history go in the user message. A message of actions that all worked ends the command, with no second call; Claude keeps a task going by asking for a screenshot in the same message.

Measured on this Mac with Haiku 5.5 at low effort: reading a terminal on the other monitor took 2.4 s (one screenshot). Typing a sentence into TextEdit and bolding a word took about 10 s over several steps.

## The Claude wire format

`internal/brain/anthropic.go` speaks the Messages API over plain `net/http`, so each step of the loop is visible:

```jsonc
// 1. We send the command, the tools, and a system prompt with live context.
POST /v1/messages   (x-api-key, anthropic-version: 2023-06-01)
{ "model": "claude-haiku-5-5", "max_tokens": 1024,
  "system": "You are Jarvis... Displays (numbered left to right):\n1. DELL U2723QE (external) ...",
  "tools": [{ "name": "open_app", "input_schema": { ... } }, ...],
  "messages": [{ "role": "user", "content": [{ "type": "text", "text": "open chrome on the left monitor" }] }] }

// 2. Claude answers with a tool call.
{ "stop_reason": "tool_use",
  "content": [{ "type": "tool_use", "id": "toolu_1", "name": "open_app",
                "input": { "name": "Google Chrome", "screen": "left" } }] }

// 3. We forward name+input to Hammerspoon unchanged, then send back the
//    assistant turn verbatim plus a tool_result that references its id.
{ "role": "user", "content": [{ "type": "tool_result", "tool_use_id": "toolu_1",
                                "content": "{\"launched\":\"Google Chrome\",\"placing\":true}" }] }

// 4. Repeat until stop_reason is "end_turn"; the text is what gets spoken.
{ "stop_reason": "end_turn", "content": [{ "type": "text", "text": "Chrome is on the left monitor." }] }
```

Tool names match bridge actions one to one, so adding a capability is two steps: add a Lua function to `actions`, then add a schema to `brain.Tools`. Bridge failures go back as `"is_error": true` tool results, so Claude can recover on its own (for example by trying a different app name or calling `list_windows`). Requests that fail with 429, 5xx or 529 (overloaded) are retried with exponential backoff.

## Hammerspoon bridge

`hammerspoon/jarvis.lua` is an `hs.httpserver` bound to `localhost` only. It requires an `X-Jarvis-Token` header that matches `~/.jarvis_token`, which is created with mode 600.

```sh
curl -s localhost:8765 -H "X-Jarvis-Token: $(cat ~/.jarvis_token)" \
  -d '{"action":"move_window","args":{"app":"Slack","screen":"laptop","position":"right"}}'
```

| Action | Args |
|---|---|
| `list_screens` | (none) |
| `list_windows` | `app?` |
| `open_app` | `name`, `screen?`, `position?` |
| `move_window` | `app?`, `title?`, `screen?`, `position?`, `frame?` (absolute, for restoring) |
| `open_url` | `url`, `browser?`, `new_window?`, `screen?`, `position?` (with no placement it opens as a new tab) |
| `browser_tab` | `command`: `new` \| `close` \| `next` \| `previous` \| `goto` (+`index`) \| `last` \| `reopen` \| `reload` \| `back` \| `forward`; `url?`, `browser?` |
| `list_tabs` / `switch_tab` | `browser?` / `query` (part of the title or URL); Chromium browsers (Chrome, Comet, Arc, Brave, Edge, Dia, Vivaldi, Opera) and Safari |
| `merge_windows` | `browser?`: reopens other windows' tabs in the front window |
| `split_screen` | `left`, `right`, `screen?`, `native?` (default true: macOS Split View) |
| `exit_split` | `app?` or `screen?` |
| `system_info` | (none): default browser and frontmost app, sent to Claude with every command |
| `focus_app` / `hide_app` / `quit_app` | `name` |
| `set_volume` | `level` (0–100) or `delta` |
| `media` | `command`: `playpause` \| `next` \| `previous` \| `mute` |
| `computer` | `action` (a computer toolset member: `screenshot`, `zoom`, `left_click`, `type`, `key`, `scroll`, ...), `input`, `session` |
| `use_screen` | `screen`, `session`: which display `computer` sees for the rest of the command |

Positions: `full`, `fullscreen`, `minimize`, `center`, `left`, `right`, `top`, `bottom`, `top_left`, `top_right`, `bottom_left`, `bottom_right`, `left_third`, `center_third`, `right_third`, `left_two_thirds`, `right_two_thirds`.

Tab commands use each browser's own keyboard shortcuts, so they work in any browser without extra permissions. Listing and switching tabs by name uses JavaScript for Automation (JXA). `open_url` with `new_window` launches Chromium browsers with `--new-window` and places whichever window appears that wasn't there before. These jobs run through a queue: "open A on the left, B on the right" arrives as two back-to-back requests, and if both waited for "a new window" at the same time, both would claim A. That happened in testing.

`open_app` returns as soon as the app launches. It then polls for the window (up to 10 seconds) and places it when it appears. Hammerspoon garbage-collects timers that nothing references, which silently cancels them, so every pending timer is kept in `M.pending` until it fires. Windows in native fullscreen are taken out of fullscreen first, and the move is delayed until that animation finishes.

## Tests

```sh
make test          # unit tests
make race          # same, with the race detector
make integration   # runs the real whisper-server on speech synthesized by `say`
```

- **Full tool loop** (`brain_test.go`): `httptest` fakes of both the Claude API and Hammerspoon. The tests assert:
  - the live screen layout is in the system prompt
  - the `tool_use` turn is echoed back and paired with its `tool_result`
  - bridge errors reach Claude as `is_error`
  - history feeds the next prompt
  - 529s are retried
  - the step limit holds
- **Wake word** (`wake_test.go`): table-driven. Covers the word at the start, middle and end of a sentence, "hey" and "ok" prefixes, misspellings, the wake word alone, word boundaries ("Jarvisville"), and hallucination filtering.
- **WAV encoding**: every header field and the sample byte order.
- **VAD**: synthetic sine-plus-noise audio covers calibration, preroll presence, hangover length, click rejection, single-frame spikes, max length and reset.
- **Assistant**: the wake gate and follow-up window with an injected clock, voice and wake toggles, and an end-to-end `Segment → Run` pipeline test fed with synthetic frames.
- **State**: latest-wins notification, compare-and-set, and concurrent writers under `-race`.

## Design notes

- **Why "hey" only counts as the first word.** Treating "hey" like a name and matching it anywhere would trigger on half of all conversations nearby. Matching only at the start of an utterance keeps it usable without a name. The wake word toggle in the menu is still there for quiet rooms.
- **No whisper prompt by default.** I first set whisper's `--prompt "Jarvis"` to bias recognition toward the name. In the integration test, that made whisper *drop* the wake word: it returned "open chrome on the left monitor". A plausible explanation is that whisper treats the prompt as text that was already said. Without a prompt, the transcript was exactly "Jarvis, open Chrome on the left monitor." So the option still exists but is off.
- **Energy VAD rather than a neural VAD.** An energy VAD has no model and no cgo beyond malgo, and it's easy to reason about and test. Calibration plus a slowly adapting noise floor plus hysteresis is enough for a desk environment. Silero VAD is the obvious upgrade for noisy rooms.
- **A whisper-server process rather than cgo bindings.** It keeps the Go build pure apart from malgo, isolates crashes, and Homebrew ships the binary with Metal enabled.
- **Raw HTTP rather than the SDK.** About 150 lines, and the protocol is the interesting part of the project.
- **Haiku by default.** In the tool loop, latency matters more than reasoning depth, and most commands take one or two round trips.

## Project layout

```
cmd/jarvis/          wiring, flags, lifecycle, text REPL
internal/assistant/  orchestrator: voice pipeline, wake gate, follow-up window
internal/audio/      malgo capture + playback, VAD, WAV
internal/brain/      Messages API client, tools, prompt, history, tool loop
internal/bridge/     Hammerspoon HTTP client
internal/config/     .env + environment
internal/speech/     Kokoro neural TTS (sherpa-onnx) + `say` fallback
internal/state/      shared state store
internal/stt/        whisper-server supervisor + client
internal/tray/       menu bar
internal/wake/       wake word + hallucination filter
hammerspoon/         jarvis.lua bridge + curl tests
scripts/             installers
```

## Limitations and ideas

- Barge-in uses a learned echo gain rather than real acoustic echo cancellation. Very loud playback or music can make interrupting harder. macOS's voice-processing audio unit would be the proper fix, but miniaudio doesn't expose it.
- Split View automation depends on the macOS 26 UI (menu names, picker behaviour) and English menu titles.
- The energy VAD can be fooled by music or a TV. Turn the wake word on (the default) in shared spaces.
- Possible next steps: streaming responses so speech starts sooner, Silero VAD, a launchd agent to start Jarvis at login.
