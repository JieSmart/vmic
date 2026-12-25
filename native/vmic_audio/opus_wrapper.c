/*
 * opus_wrapper.c — fixed-arity shims for Opus's variadic controls.
 *
 * Why this file exists (Spec 01 §4.1): opus_encoder_ctl and opus_decoder_ctl
 * are C variadic functions. Go's purego can only call functions with a known,
 * fixed signature, and hand-rolling the arm64 variadic calling convention is
 * exactly the ABI mismatch that corrupts the stack. These wrappers take one
 * named argument each and pass it on, so Go calls a plain four-register
 * function and the variadic call stays inside C, where the compiler handles it.
 *
 * Every symbol returns an Opus error code: 0 (OPUS_OK) on success, negative on
 * failure, passed through unchanged.
 */

#include "vmic_audio.h"

#include <opus.h>

VMIC_EXPORT int32_t vmic_opus_set_bitrate(void *enc, int32_t bitrate_bps) {
    if (!enc) return OPUS_BAD_ARG;
    /* OPUS_SET_BITRATE takes an opus_int32; an explicit int32_t keeps the
       variadic promotion the same on every compiler. */
    opus_int32 v = (opus_int32)bitrate_bps;
    return (int32_t)opus_encoder_ctl((OpusEncoder *)enc, OPUS_SET_BITRATE(v));
}

VMIC_EXPORT int32_t vmic_opus_set_signal(void *enc, int32_t signal) {
    if (!enc) return OPUS_BAD_ARG;
    opus_int32 v = (opus_int32)signal;
    return (int32_t)opus_encoder_ctl((OpusEncoder *)enc, OPUS_SET_SIGNAL(v));
}

VMIC_EXPORT int32_t vmic_opus_set_inband_fec(void *enc, int32_t enabled) {
    if (!enc) return OPUS_BAD_ARG;
    opus_int32 v = enabled ? 1 : 0;
    return (int32_t)opus_encoder_ctl((OpusEncoder *)enc, OPUS_SET_INBAND_FEC(v));
}

VMIC_EXPORT int32_t vmic_opus_set_packet_loss_perc(void *enc, int32_t perc) {
    if (!enc) return OPUS_BAD_ARG;
    if (perc < 0) perc = 0;
    if (perc > 100) perc = 100;
    opus_int32 v = (opus_int32)perc;
    return (int32_t)opus_encoder_ctl((OpusEncoder *)enc, OPUS_SET_PACKET_LOSS_PERC(v));
}

VMIC_EXPORT int32_t vmic_opus_set_dtx(void *enc, int32_t enabled) {
    if (!enc) return OPUS_BAD_ARG;
    opus_int32 v = enabled ? 1 : 0;
    return (int32_t)opus_encoder_ctl((OpusEncoder *)enc, OPUS_SET_DTX(v));
}

VMIC_EXPORT int32_t vmic_opus_set_complexity(void *enc, int32_t complexity) {
    if (!enc) return OPUS_BAD_ARG;
    if (complexity < 0) complexity = 0;
    if (complexity > 10) complexity = 10;
    opus_int32 v = (opus_int32)complexity;
    return (int32_t)opus_encoder_ctl((OpusEncoder *)enc, OPUS_SET_COMPLEXITY(v));
}

VMIC_EXPORT int32_t vmic_opus_encoder_reset(void *enc) {
    if (!enc) return OPUS_BAD_ARG;
    return (int32_t)opus_encoder_ctl((OpusEncoder *)enc, OPUS_RESET_STATE);
}

VMIC_EXPORT int32_t vmic_opus_decoder_reset(void *dec) {
    if (!dec) return OPUS_BAD_ARG;
    return (int32_t)opus_decoder_ctl((OpusDecoder *)dec, OPUS_RESET_STATE);
}
