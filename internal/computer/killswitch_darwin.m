//go:build darwin && cgo

#import "platform_darwin_internal.h"
#import <pthread.h>

extern void hoxiGoComputerKillSwitchTriggered(uint64_t token);

static const double kHoxiDoubleEscWindowSec = 0.60;
static const int64_t kHoxiEscapeKeyCode = 53;

@interface HoxiKillSwitchState : NSObject
@property(nonatomic, assign) uint64_t token;
@property(nonatomic, assign) CFMachPortRef tap;
@property(nonatomic, assign) CFRunLoopRef runLoop;
@property(nonatomic, assign) CFRunLoopSourceRef source;
@property(nonatomic, assign) CFAbsoluteTime lastEscAt;
@property(nonatomic, assign) BOOL started;
@property(atomic, assign) BOOL stopped;
@property(nonatomic, strong) dispatch_semaphore_t readySem;
@property(nonatomic, strong) dispatch_semaphore_t exitSem;
@end

@implementation HoxiKillSwitchState
@end

static pthread_mutex_t gKillSwitchLock = PTHREAD_MUTEX_INITIALIZER;
static HoxiKillSwitchState *gKillSwitch = nil;

static CGEventRef hoxiKillSwitchTapCallback(CGEventTapProxy proxy, CGEventType type, CGEventRef event, void *refcon) {
    (void)proxy;
    HoxiKillSwitchState *st = (__bridge HoxiKillSwitchState *)refcon;
    if (st == nil) {
        return event;
    }
    if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
        if (!st.stopped && st.tap != NULL) {
            CGEventTapEnable(st.tap, true);
        }
        return event;
    }
    if (type != kCGEventKeyDown || event == NULL) {
        return event;
    }
    // Never trigger on Hoxi's own synthetic keystrokes.
    if (CGEventGetIntegerValueField(event, kCGEventSourceUserData) == HOXI_COMPUTER_SYNTHETIC_EVENT_TAG) {
        return event;
    }
    // Inspect ONLY physical Escape key presses without modifiers or autorepeat.
    if (CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode) != kHoxiEscapeKeyCode) {
        return event;
    }
    if (CGEventGetIntegerValueField(event, kCGKeyboardEventAutorepeat) != 0) {
        return event;
    }
    CGEventFlags modFlags = CGEventGetFlags(event) &
        (kCGEventFlagMaskCommand | kCGEventFlagMaskControl | kCGEventFlagMaskAlternate | kCGEventFlagMaskShift);
    if (modFlags != 0) {
        return event;
    }

    CFAbsoluteTime now = CFAbsoluteTimeGetCurrent();
    if (st.lastEscAt > 0 && (now - st.lastEscAt) <= kHoxiDoubleEscWindowSec) {
        st.lastEscAt = 0;
        uint64_t tok = st.token;
        dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INTERACTIVE, 0), ^{
            hoxiGoComputerKillSwitchTriggered(tok);
        });
    } else {
        st.lastEscAt = now;
    }
    return event;
}

static void *hoxiKillSwitchThread(void *arg) {
    @autoreleasepool {
        HoxiKillSwitchState *st = CFBridgingRelease(arg);
        CGEventMask mask = CGEventMaskBit(kCGEventKeyDown);
        CFMachPortRef tap = CGEventTapCreate(
            kCGSessionEventTap,
            kCGHeadInsertEventTap,
            kCGEventTapOptionDefault,
            mask,
            hoxiKillSwitchTapCallback,
            (__bridge void *)st
        );
        if (tap == NULL) {
            tap = CGEventTapCreate(
                kCGSessionEventTap,
                kCGHeadInsertEventTap,
                kCGEventTapOptionListenOnly,
                mask,
                hoxiKillSwitchTapCallback,
                (__bridge void *)st
            );
        }
        if (tap == NULL) {
            st.started = NO;
            dispatch_semaphore_signal(st.readySem);
            dispatch_semaphore_signal(st.exitSem);
            return NULL;
        }
        CFRunLoopSourceRef source = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, tap, 0);
        if (source == NULL) {
            CFMachPortInvalidate(tap);
            CFRelease(tap);
            st.started = NO;
            dispatch_semaphore_signal(st.readySem);
            dispatch_semaphore_signal(st.exitSem);
            return NULL;
        }
        CFRunLoopRef rl = CFRunLoopGetCurrent();
        CFRetain(rl);

        pthread_mutex_lock(&gKillSwitchLock);
        st.tap = tap;
        st.source = source;
        st.runLoop = rl;
        st.started = YES;
        BOOL alreadyStopped = st.stopped;
        pthread_mutex_unlock(&gKillSwitchLock);

        if (!alreadyStopped) {
            CFRunLoopAddSource(rl, source, kCFRunLoopCommonModes);
            CGEventTapEnable(tap, true);
        }
        dispatch_semaphore_signal(st.readySem);

        if (!alreadyStopped) {
            while (!st.stopped) {
                CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0.2, false);
            }
        }

        CGEventTapEnable(tap, false);
        CFRunLoopRemoveSource(rl, source, kCFRunLoopCommonModes);
        CFMachPortInvalidate(tap);
        pthread_mutex_lock(&gKillSwitchLock);
        st.tap = NULL;
        st.source = NULL;
        st.runLoop = NULL;
        pthread_mutex_unlock(&gKillSwitchLock);
        CFRelease(source);
        CFRelease(tap);
        CFRelease(rl);
        dispatch_semaphore_signal(st.exitSem);
    }
    return NULL;
}

static void hoxiKillSwitchStopLocked(void) {
    HoxiKillSwitchState *st = gKillSwitch;
    if (st == nil) {
        return;
    }
    gKillSwitch = nil;
    st.stopped = YES;
    if (st.tap != NULL) {
        CGEventTapEnable(st.tap, false);
    }
    CFRunLoopRef rl = st.runLoop;
    if (rl != NULL) {
        CFRetain(rl);
    }
    pthread_mutex_unlock(&gKillSwitchLock);

    if (rl != NULL) {
        CFRunLoopStop(rl);
        CFRunLoopWakeUp(rl);
        CFRelease(rl);
    }
    dispatch_semaphore_wait(st.exitSem, dispatch_time(DISPATCH_TIME_NOW, 1 * NSEC_PER_SEC));

    pthread_mutex_lock(&gKillSwitchLock);
}

int hoxi_computer_killswitch_start(uint64_t token) {
    if (!AXIsProcessTrusted()) {
        return 0;
    }
    pthread_mutex_lock(&gKillSwitchLock);
    if (gKillSwitch != nil) {
        hoxiKillSwitchStopLocked();
    }
    HoxiKillSwitchState *st = [[HoxiKillSwitchState alloc] init];
    st.token = token;
    st.readySem = dispatch_semaphore_create(0);
    st.exitSem = dispatch_semaphore_create(0);
    gKillSwitch = st;

    pthread_t tid;
    pthread_attr_t attr;
    pthread_attr_init(&attr);
    pthread_attr_setdetachstate(&attr, PTHREAD_CREATE_DETACHED);
    void *retainedArg = (void *)CFBridgingRetain(st);
    int rc = pthread_create(&tid, &attr, hoxiKillSwitchThread, retainedArg);
    pthread_attr_destroy(&attr);
    if (rc != 0) {
        CFRelease(retainedArg);
        gKillSwitch = nil;
        pthread_mutex_unlock(&gKillSwitchLock);
        return 0;
    }
    pthread_mutex_unlock(&gKillSwitchLock);

    long waited = dispatch_semaphore_wait(st.readySem, dispatch_time(DISPATCH_TIME_NOW, 2 * NSEC_PER_SEC));
    pthread_mutex_lock(&gKillSwitchLock);
    BOOL ok = (waited == 0 && gKillSwitch == st && st.started);
    if (!ok && gKillSwitch == st) {
        hoxiKillSwitchStopLocked();
    }
    pthread_mutex_unlock(&gKillSwitchLock);
    return ok ? 1 : 0;
}

void hoxi_computer_killswitch_stop(uint64_t token) {
    pthread_mutex_lock(&gKillSwitchLock);
    if (gKillSwitch != nil && gKillSwitch.token == token) {
        hoxiKillSwitchStopLocked();
    }
    pthread_mutex_unlock(&gKillSwitchLock);
}
