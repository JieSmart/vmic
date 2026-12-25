/*
 * vmic_audio.h — the two things libvmic_audio exports: the Opus shims of
 * opus_wrapper.c and, on macOS, the CoreAudio output player of
 * coreaudio_out_darwin.c.
 *
 * Everything here is C ABI with fixed arguments, which is what purego can call.
 */

#ifndef VMIC_AUDIO_H
#define VMIC_AUDIO_H

#include <stdint.h>

#ifdef _WIN32
#  ifdef VMIC_AUDIO_BUILD
#    define VMIC_EXPORT __declspec(dllexport)
#  else
#    define VMIC_EXPORT __declspec(dllimport)
#  endif
#else
#  define VMIC_EXPORT __attribute__((visibility("default")))
#endif

#ifdef __cplusplus
extern "C" {
#endif

/* ---- Opus non-variadic controls (all platforms) ------------------------- */

VMIC_EXPORT int32_t vmic_opus_set_bitrate(void *enc, int32_t bitrate_bps);
VMIC_EXPORT int32_t vmic_opus_set_signal(void *enc, int32_t signal);
VMIC_EXPORT int32_t vmic_opus_set_inband_fec(void *enc, int32_t enabled);
VMIC_EXPORT int32_t vmic_opus_set_packet_loss_perc(void *enc, int32_t perc);
VMIC_EXPORT int32_t vmic_opus_set_dtx(void *enc, int32_t enabled);
VMIC_EXPORT int32_t vmic_opus_set_complexity(void *enc, int32_t complexity);
VMIC_EXPORT int32_t vmic_opus_encoder_reset(void *enc);
VMIC_EXPORT int32_t vmic_opus_decoder_reset(void *dec);

/* ---- CoreAudio output player (macOS only) ------------------------------- */

#ifdef __APPLE__

typedef struct vmic_ca_player vmic_ca_player_t;

/*
 * Opens an output stream on device_id (BlackHole 2ch, or 0 for the default
 * output) at sample_rate, with channels interleaved and a ring holding
 * ring_capacity_frames frames (9600 = 200ms at 48kHz).
 *
 * Returns NULL when the device cannot be opened; the caller reports that as
 * "the virtual microphone is not ready" rather than starting silently.
 */
VMIC_EXPORT vmic_ca_player_t *vmic_ca_create(uint32_t device_id, double sample_rate,
                                             uint32_t channels, uint32_t ring_capacity_frames);

VMIC_EXPORT int32_t vmic_ca_start(vmic_ca_player_t *p);
VMIC_EXPORT int32_t vmic_ca_stop(vmic_ca_player_t *p);
VMIC_EXPORT void   vmic_ca_destroy(vmic_ca_player_t *p);

/*
 * Writes interleaved float32 frames from an ordinary goroutine. Never blocks:
 * when the ring is full the extra frames are dropped and counted. Returns how
 * many frames were written.
 */
VMIC_EXPORT uint32_t vmic_ca_write(vmic_ca_player_t *p, const float *interleaved_pcm, uint32_t frames);

/* Frames waiting to be played, for the jitter and statistics displays. */
VMIC_EXPORT uint32_t vmic_ca_buffered_frames(vmic_ca_player_t *p);

/* Frames the render callback had to fill with silence, and that were dropped. */
VMIC_EXPORT uint64_t vmic_ca_underrun_count(vmic_ca_player_t *p);
VMIC_EXPORT uint64_t vmic_ca_overrun_count(vmic_ca_player_t *p);

#endif /* __APPLE__ */

#ifdef __cplusplus
}
#endif

#endif /* VMIC_AUDIO_H */
