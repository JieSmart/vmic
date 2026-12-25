/*
 * coreaudio_out_darwin.c — the CoreAudio output path, in C, with no Go on the
 * real-time thread.
 *
 * This is the B1 constraint (Spec 01 §4.2, DESIGN §4.4): a CoreAudio HAL
 * render callback runs on a real-time thread where blocking, allocating or
 * entering another runtime's scheduler produces dropouts or a deadlock, and Go's
 * garbage collector can stop the world. So the callback stays here, in C, and
 * touches only:
 *
 *   - two atomic indices of a single-producer/single-consumer ring buffer,
 *   - a memcpy from that ring,
 *   - memset for silence on underrun.
 *
 * No malloc, no free, no locks, no logging, no callbacks into Go. The Go side
 * writes through vmic_ca_write from an ordinary goroutine, which is where any
 * blocking belongs.
 *
 * The ring is a classic SPSC buffer of float32 frames: the writer advances the
 * head, the reader the tail, and each index is its own atomic so the two
 * threads never share a cache line they both write.
 */

#include "vmic_audio.h"

#ifdef __APPLE__

#include <AudioToolbox/AudioToolbox.h>
#include <AudioUnit/AudioUnit.h>
#include <CoreAudio/CoreAudio.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>

struct vmic_ca_player {
    AudioUnit unit;
    uint32_t channels;
    double sample_rate;

    /* The ring: frames of `channels` interleaved float32. */
    float *ring;
    uint32_t capacity;      /* frames */
    uint32_t mask;          /* capacity - 1, capacity is a power of two */
    _Atomic uint32_t head;  /* written by the producer (Go) */
    _Atomic uint32_t tail;  /* written by the consumer (HAL thread) */
    _Atomic uint64_t underruns;
    _Atomic uint64_t overruns;
    _Atomic int running;
};

/*
 * The render callback: fill `frames` frames, or as much as the ring holds and
 * silence for the rest. Called on the HAL's real-time thread.
 */
static OSStatus vmic_ca_render(void *refCon, AudioUnitRenderActionFlags *flags,
                               const AudioTimeStamp *ts, UInt32 bus,
                               UInt32 frames, AudioBufferList *data) {
    (void)flags;
    (void)ts;
    (void)bus;
    struct vmic_ca_player *p = (struct vmic_ca_player *)refCon;

    float *out = (float *)data->mBuffers[0].mData;
    if (!out || !p || !p->ring) {
        return noErr;
    }

    uint32_t ch = p->channels;
    uint32_t head = atomic_load_explicit(&p->head, memory_order_acquire);
    uint32_t tail = atomic_load_explicit(&p->tail, memory_order_relaxed);

    uint32_t available = head - tail; /* wraps correctly: unsigned arithmetic */
    uint32_t take = frames < available ? frames : available;
    if (take > p->capacity) take = p->capacity;

    /* Copy the interleaved frames available, a frame at a time through the
       power-of-two ring so the wrap is a mask and not a branch per frame. */
    uint32_t written = 0;
    while (written < take) {
        uint32_t chunk = take - written;
        uint32_t idx = (tail + written) & p->mask;
        uint32_t untilWrap = p->capacity - idx;
        if (chunk > untilWrap) chunk = untilWrap;
        memcpy(out + (size_t)written * ch, p->ring + (size_t)idx * ch,
               (size_t)chunk * ch * sizeof(float));
        written += chunk;
    }
    if (written < frames) {
        /* Underrun: silence the rest. memset, never a loop with logic. */
        memset(out + (size_t)written * ch, 0,
               (size_t)(frames - written) * ch * sizeof(float));
        atomic_fetch_add_explicit(&p->underruns, frames - written, memory_order_relaxed);
    }

    if (take > 0) {
        atomic_store_explicit(&p->tail, tail + take, memory_order_release);
    }
    return noErr;
}

VMIC_EXPORT vmic_ca_player_t *vmic_ca_create(uint32_t device_id, double sample_rate,
                                             uint32_t channels, uint32_t ring_capacity_frames) {
    if (channels < 1 || channels > 8) return NULL;

    /* Round the ring up to a power of two so the mask works; grow rather than
       shrink, since a shorter ring only means more underruns. */
    uint32_t cap = 1;
    while (cap < ring_capacity_frames) cap <<= 1;

    struct vmic_ca_player *p = (struct vmic_ca_player *)calloc(1, sizeof(*p));
    if (!p) return NULL;
    p->channels = channels;
    p->sample_rate = sample_rate;
    p->capacity = cap;
    p->mask = cap - 1;
    p->ring = (float *)calloc((size_t)cap * channels, sizeof(float));
    if (!p->ring) {
        free(p);
        return NULL;
    }
    atomic_init(&p->head, 0);
    atomic_init(&p->tail, 0);
    atomic_init(&p->underruns, 0);
    atomic_init(&p->overruns, 0);
    atomic_init(&p->running, 0);

    /* A default-output unit, pointed at the device the user chose. */
    AudioComponentDescription desc = {
        .componentType = kAudioUnitType_Output,
        .componentSubType = kAudioUnitSubType_DefaultOutput,
        .componentManufacturer = kAudioUnitManufacturer_Apple,
        .componentFlags = 0,
        .componentFlagsMask = 0,
    };
    AudioComponent comp = AudioComponentFindNext(NULL, &desc);
    if (!comp) {
        vmic_ca_destroy(p);
        return NULL;
    }
    if (AudioComponentInstanceNew(comp, &p->unit) != noErr) {
        vmic_ca_destroy(p);
        return NULL;
    }

    /* Bind the device before setting the format, so the format is the one the
       chosen device will take. An unset 0 keeps the system default. */
    if (device_id != 0) {
        AudioObjectPropertyAddress prop = {
            .mSelector = kAudioOutputUnitProperty_CurrentDevice,
            .mScope = kAudioObjectPropertyScopeGlobal,
            .mElement = kAudioObjectPropertyElementMain,
        };
        AudioUnitSetProperty(p->unit, prop.mSelector, prop.mScope, prop.mElement,
                             &device_id, sizeof(device_id));
    }

    /* Ask for exactly the format the adapter produces: float32 interleaved at
       the requested rate and channel count. */
    AudioStreamBasicDescription fmt = {0};
    fmt.mSampleRate = sample_rate;
    fmt.mFormatID = kAudioFormatLinearPCM;
    fmt.mFormatFlags = kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked;
    fmt.mChannelsPerFrame = channels;
    fmt.mFramesPerPacket = 1;
    fmt.mBitsPerChannel = 32;
    fmt.mBytesPerFrame = channels * sizeof(float);
    fmt.mBytesPerPacket = fmt.mBytesPerFrame * fmt.mFramesPerPacket;
    if (AudioUnitSetProperty(p->unit, kAudioUnitProperty_StreamFormat,
                             kAudioUnitScope_Output, 0, &fmt, sizeof(fmt)) != noErr) {
        vmic_ca_destroy(p);
        return NULL;
    }

    AURenderCallbackStruct cb = {.inputProc = vmic_ca_render, .inputProcRefCon = p};
    if (AudioUnitSetProperty(p->unit, kAudioUnitProperty_SetRenderCallback,
                             kAudioUnitScope_Input, 0, &cb, sizeof(cb)) != noErr) {
        vmic_ca_destroy(p);
        return NULL;
    }

    if (AudioUnitInitialize(p->unit) != noErr) {
        vmic_ca_destroy(p);
        return NULL;
    }
    return p;
}

VMIC_EXPORT int32_t vmic_ca_start(vmic_ca_player_t *p) {
    if (!p || !p->unit) return -1;
    if (atomic_exchange_explicit(&p->running, 1, memory_order_acq_rel)) return 0;
    OSStatus st = AudioOutputUnitStart(p->unit);
    if (st != noErr) {
        atomic_store_explicit(&p->running, 0, memory_order_release);
        return (int32_t)st;
    }
    return 0;
}

VMIC_EXPORT int32_t vmic_ca_stop(vmic_ca_player_t *p) {
    if (!p) return -1;
    atomic_store_explicit(&p->running, 0, memory_order_release);
    if (!p->unit) return 0;
    OSStatus st = AudioOutputUnitStop(p->unit);
    return (int32_t)st;
}

VMIC_EXPORT void vmic_ca_destroy(vmic_ca_player_t *p) {
    if (!p) return;
    if (p->unit) {
        AudioOutputUnitStop(p->unit);
        AudioUnitUninitialize(p->unit);
        AudioComponentInstanceDispose(p->unit);
        p->unit = NULL;
    }
    free(p->ring);
    p->ring = NULL;
    free(p);
}

VMIC_EXPORT uint32_t vmic_ca_write(vmic_ca_player_t *p, const float *pcm, uint32_t frames) {
    if (!p || !pcm || frames == 0) return 0;

    uint32_t head = atomic_load_explicit(&p->head, memory_order_relaxed);
    uint32_t tail = atomic_load_explicit(&p->tail, memory_order_acquire);

    uint32_t used = head - tail;
    uint32_t free = p->capacity - used;
    uint32_t put = frames < free ? frames : free;
    uint32_t ch = p->channels;

    uint32_t done = 0;
    while (done < put) {
        uint32_t chunk = put - done;
        uint32_t idx = (head + done) & p->mask;
        uint32_t untilWrap = p->capacity - idx;
        if (chunk > untilWrap) chunk = untilWrap;
        memcpy(p->ring + (size_t)idx * ch, pcm + (size_t)done * ch,
               (size_t)chunk * ch * sizeof(float));
        done += chunk;
    }
    if (put > 0) {
        atomic_store_explicit(&p->head, head + put, memory_order_release);
    }
    if (put < frames) {
        /* The ring is full: drop what is left rather than block the caller,
           which is what keeps the main audio path moving (Spec 02 §3.3). */
        atomic_fetch_add_explicit(&p->overruns, frames - put, memory_order_relaxed);
    }
    return put;
}

VMIC_EXPORT uint32_t vmic_ca_buffered_frames(vmic_ca_player_t *p) {
    if (!p) return 0;
    uint32_t head = atomic_load_explicit(&p->head, memory_order_acquire);
    uint32_t tail = atomic_load_explicit(&p->tail, memory_order_acquire);
    return head - tail;
}

VMIC_EXPORT uint64_t vmic_ca_underrun_count(vmic_ca_player_t *p) {
    if (!p) return 0;
    return atomic_load_explicit(&p->underruns, memory_order_relaxed);
}

VMIC_EXPORT uint64_t vmic_ca_overrun_count(vmic_ca_player_t *p) {
    if (!p) return 0;
    return atomic_load_explicit(&p->overruns, memory_order_relaxed);
}

#endif /* __APPLE__ */
