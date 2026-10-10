#ifndef JARVIS_DUPLEX_H
#define JARVIS_DUPLEX_H

#include <stdint.h>

// One process-wide Voice Processing I/O unit (see duplex_darwin.go), mono at
// one rate for both mic (int16) and speaker (float32).
// Returns 0 on success or the failing OSStatus; *stage names the step.
int duplex_start(double rate, uintptr_t handle, const char **stage);
void duplex_stop(void);

// Playback. duplex_play copies samples and starts playing them, replacing
// anything still playing. duplex_flush silences output immediately.
void duplex_play(const float *samples, int n);
void duplex_flush(void);
// Samples of the current clip not yet handed to the hardware (0 = done).
int duplex_remaining(void);
// Peak chunk RMS (float scale) rendered since the last call; resets it.
float duplex_take_level(void);
// Copies up to max mic samples (at the unit rate) into dst; returns the count.
int duplex_read_mic(int16_t *dst, int max);
// Mic samples dropped because nobody read them in time.
unsigned long long duplex_mic_overflow(void);

#endif
