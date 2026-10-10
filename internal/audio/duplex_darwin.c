// Echo-cancelled full-duplex audio through Apple's Voice Processing I/O unit.
//
// VPIO is the audio unit FaceTime uses. It captures the mic and plays the
// speaker in one unit, and because it knows exactly what it is playing it can
// subtract that signal (after the room has smeared it) from the mic: acoustic
// echo cancellation. Everything the assistant says goes out through bus 0
// here, so the mic stream on bus 1 is (mostly) just the user.
//
// Threading: both callbacks run on CoreAudio's real-time thread and must not
// block or allocate. Playback state is handed over through atomics only.

#include "duplex.h"

#include <AudioToolbox/AudioToolbox.h>
#include <math.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>


typedef struct {
	float *data;
	int n;
	_Atomic int pos;
} clip;

static AudioUnit unit;
static uintptr_t go_handle;
static int16_t *mic_buf;
static UInt32 mic_cap; // samples

static _Atomic(clip *) current;
static clip *retired; // previous clip; freed on the next play (render is long done with it)
static _Atomic float level;

// Mic ring buffer, single producer (the IO thread) and single consumer (a Go
// goroutine polling duplex_read_mic). The IO thread must never call into Go:
// it also renders the speaker, so any pause there is a gap in the voice.
#define MIC_RING (1 << 17) // samples, ~5 s at 24 kHz; power of two
static int16_t mic_ring[MIC_RING];
static _Atomic uint64_t mic_w, mic_r;
static _Atomic uint64_t mic_overflow;

static OSStatus on_input(void *ref, AudioUnitRenderActionFlags *flags, const AudioTimeStamp *ts,
                         UInt32 bus, UInt32 frames, AudioBufferList *unused) {
	if (frames > mic_cap) return kAudio_ParamError;
	AudioBufferList abl;
	abl.mNumberBuffers = 1;
	abl.mBuffers[0].mNumberChannels = 1;
	abl.mBuffers[0].mDataByteSize = frames * sizeof(int16_t);
	abl.mBuffers[0].mData = mic_buf;
	OSStatus st = AudioUnitRender(unit, flags, ts, 1, frames, &abl);
	if (st != noErr) return st;
	uint64_t w = atomic_load_explicit(&mic_w, memory_order_relaxed);
	uint64_t r = atomic_load_explicit(&mic_r, memory_order_acquire);
	if (w - r + frames > MIC_RING) {
		atomic_fetch_add(&mic_overflow, frames);
		return noErr; // consumer stalled: drop this chunk
	}
	for (UInt32 i = 0; i < frames; i++) mic_ring[(w + i) & (MIC_RING - 1)] = mic_buf[i];
	atomic_store_explicit(&mic_w, w + frames, memory_order_release);
	return noErr;
}

static OSStatus on_render(void *ref, AudioUnitRenderActionFlags *flags, const AudioTimeStamp *ts,
                          UInt32 bus, UInt32 frames, AudioBufferList *io) {
	float *out = (float *)io->mBuffers[0].mData;
	memset(out, 0, frames * sizeof(float));

	clip *c = atomic_load(&current);
	if (!c) return noErr;
	int pos = atomic_load(&c->pos);
	int n = c->n - pos;
	if (n <= 0) return noErr;
	if (n > (int)frames) n = (int)frames;
	memcpy(out, c->data + pos, n * sizeof(float));
	// Compare-and-swap so a concurrent duplex_flush (pos = n) is not undone.
	if (!atomic_compare_exchange_strong(&c->pos, &pos, pos + n)) {
		memset(out, 0, frames * sizeof(float));
		return noErr;
	}

	double sum = 0;
	for (int i = 0; i < n; i++) sum += (double)out[i] * out[i];
	float rms = (float)sqrt(sum / frames);
	float prev = atomic_load(&level);
	while (rms > prev && !atomic_compare_exchange_weak(&level, &prev, rms)) {
	}
	return noErr;
}

static AudioStreamBasicDescription mono(double rate, int is_float) {
	AudioStreamBasicDescription f = {0};
	f.mSampleRate = rate;
	f.mFormatID = kAudioFormatLinearPCM;
	f.mChannelsPerFrame = 1;
	f.mFramesPerPacket = 1;
	if (is_float) {
		f.mFormatFlags = kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked;
		f.mBitsPerChannel = 32;
	} else {
		f.mFormatFlags = kAudioFormatFlagIsSignedInteger | kAudioFormatFlagIsPacked;
		f.mBitsPerChannel = 16;
	}
	f.mBytesPerFrame = f.mBitsPerChannel / 8;
	f.mBytesPerPacket = f.mBytesPerFrame;
	return f;
}

#define CHECK(expr, name)        \
	do {                         \
		st = (expr);             \
		if (st != noErr) {       \
			*stage = name;       \
			goto fail;           \
		}                        \
	} while (0)

int duplex_start(double rate, uintptr_t handle, const char **stage) {
	OSStatus st = noErr;
	*stage = "";
	go_handle = handle;
	atomic_store(&mic_w, 0);
	atomic_store(&mic_r, 0);


	AudioComponentDescription desc = {
	    .componentType = kAudioUnitType_Output,
	    .componentSubType = kAudioUnitSubType_VoiceProcessingIO,
	    .componentManufacturer = kAudioUnitManufacturer_Apple,
	};
	AudioComponent comp = AudioComponentFindNext(NULL, &desc);
	if (!comp) {
		*stage = "find VoiceProcessingIO";
		return -1;
	}
	CHECK(AudioComponentInstanceNew(comp, &unit), "instantiate");

	UInt32 one = 1;
	CHECK(AudioUnitSetProperty(unit, kAudioOutputUnitProperty_EnableIO, kAudioUnitScope_Input, 1, &one, sizeof one),
	      "enable input");
	CHECK(AudioUnitSetProperty(unit, kAudioOutputUnitProperty_EnableIO, kAudioUnitScope_Output, 0, &one, sizeof one),
	      "enable output");

	AudioStreamBasicDescription in = mono(rate, 0);
	AudioStreamBasicDescription out = mono(rate, 1);
	CHECK(AudioUnitSetProperty(unit, kAudioUnitProperty_StreamFormat, kAudioUnitScope_Output, 1, &in, sizeof in),
	      "mic format");
	CHECK(AudioUnitSetProperty(unit, kAudioUnitProperty_StreamFormat, kAudioUnitScope_Input, 0, &out, sizeof out),
	      "speaker format");

	AURenderCallbackStruct icb = {on_input, NULL};
	CHECK(AudioUnitSetProperty(unit, kAudioOutputUnitProperty_SetInputCallback, kAudioUnitScope_Global, 1, &icb,
	                           sizeof icb),
	      "input callback");
	AURenderCallbackStruct rcb = {on_render, NULL};
	CHECK(AudioUnitSetProperty(unit, kAudioUnitProperty_SetRenderCallback, kAudioUnitScope_Input, 0, &rcb, sizeof rcb),
	      "render callback");

	// VPIO ducks every other app's audio while it runs, which for an always-on
	// assistant would mean the user's music is permanently quieter. Ask for the
	// minimum (macOS 14+; ignore failure on older systems).
	if (__builtin_available(macOS 14.0, *)) {
		AUVoiceIOOtherAudioDuckingConfiguration duck = {.mEnableAdvancedDucking = true,
		                                                .mDuckingLevel = kAUVoiceIOOtherAudioDuckingLevelMin};
		AudioUnitSetProperty(unit, kAUVoiceIOProperty_OtherAudioDuckingConfiguration, kAudioUnitScope_Global, 0, &duck,
		                     sizeof duck);
	}

	// Automatic gain control boosts quiet input, including whatever echo is
	// left, which makes levels drift away from the VAD's calibration.
	UInt32 agcOn = 0;
	AudioUnitSetProperty(unit, kAUVoiceIOProperty_VoiceProcessingEnableAGC, kAudioUnitScope_Global, 1, &agcOn,
	                     sizeof agcOn);

	if (getenv("JARVIS_VPIO_BYPASS")) { // diagnostics: raw mic through the same unit
		UInt32 b = 1;
		AudioUnitSetProperty(unit, kAUVoiceIOProperty_BypassVoiceProcessing, kAudioUnitScope_Global, 0, &b, sizeof b);
	}

	UInt32 maxFrames = 4096, sz = sizeof maxFrames;
	AudioUnitGetProperty(unit, kAudioUnitProperty_MaximumFramesPerSlice, kAudioUnitScope_Global, 0, &maxFrames, &sz);
	mic_cap = maxFrames < 4096 ? 4096 : maxFrames;
	mic_buf = calloc(mic_cap, sizeof(int16_t));

	CHECK(AudioUnitInitialize(unit), "initialize");
	CHECK(AudioOutputUnitStart(unit), "start");
	return 0;

fail:
	if (unit) {
		AudioComponentInstanceDispose(unit);
		unit = NULL;
	}
	return st ? (int)st : -1;
}

void duplex_stop(void) {
	if (!unit) return;
	AudioOutputUnitStop(unit);
	AudioUnitUninitialize(unit);
	AudioComponentInstanceDispose(unit); // waits for in-flight callbacks
	unit = NULL;
	clip *c = atomic_exchange(&current, NULL);
	if (c) {
		free(c->data);
		free(c);
	}
	if (retired) {
		free(retired->data);
		free(retired);
		retired = NULL;
	}
	free(mic_buf);
	mic_buf = NULL;
}

void duplex_play(const float *samples, int n) {
	clip *c = calloc(1, sizeof *c);
	c->data = malloc((size_t)n * sizeof(float));
	memcpy(c->data, samples, (size_t)n * sizeof(float));
	c->n = n;
	clip *old = atomic_exchange(&current, c);
	if (retired) {
		free(retired->data);
		free(retired);
	}
	retired = old;
}

void duplex_flush(void) {
	clip *c = atomic_load(&current);
	if (c) atomic_store(&c->pos, c->n);
}

int duplex_remaining(void) {
	clip *c = atomic_load(&current);
	if (!c) return 0;
	int r = c->n - atomic_load(&c->pos);
	return r > 0 ? r : 0;
}

int duplex_read_mic(int16_t *dst, int max) {
	uint64_t r = atomic_load_explicit(&mic_r, memory_order_relaxed);
	uint64_t w = atomic_load_explicit(&mic_w, memory_order_acquire);
	int n = (int)(w - r);
	if (n > max) n = max;
	for (int i = 0; i < n; i++) dst[i] = mic_ring[(r + i) & (MIC_RING - 1)];
	atomic_store_explicit(&mic_r, r + n, memory_order_release);
	return n;
}

unsigned long long duplex_mic_overflow(void) { return atomic_load(&mic_overflow); }

float duplex_take_level(void) { return atomic_exchange(&level, 0.0f); }
