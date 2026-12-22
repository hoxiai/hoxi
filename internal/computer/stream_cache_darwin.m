//go:build darwin && cgo

#import "platform_darwin_internal.h"
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <CoreMedia/CoreMedia.h>
#import <CoreImage/CoreImage.h>
#import <ImageIO/ImageIO.h>
#import <mach/mach_time.h>
#import <math.h>

static const uint64_t kHoxiStreamIdleTTLSec = 12;
static const double kHoxiWarmFreshWaitSec = 0.35;
static const double kHoxiColdStartWaitSec = 3.0;

// A queued frame may be decoded after a click even though the window server
// displayed it before that click. An undated frame cannot prove freshness.
static double hoxiFrameEpochSec(NSDictionary *info) {
    uint64_t displayed = [info[SCStreamFrameInfoDisplayTime] unsignedLongLongValue];
    double epoch = NSDate.date.timeIntervalSince1970;
    uint64_t now = mach_absolute_time();
    if (!displayed || displayed > now) return 0;
    return epoch - CMTimeGetSeconds(CMClockMakeHostTimeFromSystemUnits(now - displayed));
}

static BOOL hoxiWindowCurrentFrame(CGWindowID windowID, CGRect *outFrame) {
    NSArray *list = CFBridgingRelease(CGWindowListCopyWindowInfo(kCGWindowListOptionIncludingWindow, windowID));
    if (![list isKindOfClass:NSArray.class] || list.count == 0) {
        return NO;
    }
    NSDictionary *row = list.firstObject;
    CGRect bounds = CGRectZero;
    if (!CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)row[(id)kCGWindowBounds], &bounds)) {
        return NO;
    }
    if (bounds.size.width < 1.0 || bounds.size.height < 1.0) {
        return NO;
    }
    if (outFrame) {
        *outFrame = bounds;
    }
    return YES;
}

static void hoxiScaledCaptureSize(CGRect frame, NSUInteger *outW, NSUInteger *outH) {
    double scale = fmin(1.0, 1600.0 / fmax(frame.size.width, frame.size.height));
    *outW = MAX((NSUInteger)1, (NSUInteger)(frame.size.width * scale));
    *outH = MAX((NSUInteger)1, (NSUInteger)(frame.size.height * scale));
}

static NSData *hoxiEncodeJPEG(CGImageRef cg) {
    if (!cg) {
        return nil;
    }
    NSMutableData *data = [NSMutableData data];
    CGImageDestinationRef dest = CGImageDestinationCreateWithData((__bridge CFMutableDataRef)data, CFSTR("public.jpeg"), 1, NULL);
    if (!dest) {
        return nil;
    }
    CGImageDestinationAddImage(dest, cg, (__bridge CFDictionaryRef)@{
        (id)kCGImageDestinationLossyCompressionQuality: @0.82,
    });
    BOOL ok = CGImageDestinationFinalize(dest);
    CFRelease(dest);
    return ok ? data : nil;
}

static NSDictionary *hoxiEncodeCapture(CGImageRef cg CF_CONSUMED, NSUInteger width, NSUInteger height) {
    NSData *jpeg = hoxiEncodeJPEG(cg);
    CGImageRelease(cg);
    if (!jpeg) return hoxiFailure(@"screen_capture_unavailable");
    return @{
        @"image": [jpeg base64EncodedStringWithOptions:0],
        @"width": @(width),
        @"height": @(height),
    };
}

@interface HoxiWindowStreamCache : NSObject <SCStreamOutput, SCStreamDelegate>
@property(nonatomic, strong) NSCondition *cond;
@property(nonatomic, strong) dispatch_queue_t sampleQueue;
@property(nonatomic, strong) dispatch_queue_t timerQueue;
@property(nonatomic, strong) dispatch_source_t idleTimer;
@property(nonatomic, strong) SCStream *stream;
@property(nonatomic, assign) CGWindowID windowID;
@property(nonatomic, assign) NSUInteger width;
@property(nonatomic, assign) NSUInteger height;
@property(nonatomic, assign) CGImageRef latestImage;
@property(nonatomic, assign) double latestFrameEpochSec;
@property(nonatomic, assign) uint64_t generation;
@property(nonatomic, assign) BOOL stopped;
@end

@implementation HoxiWindowStreamCache

+ (instancetype)shared {
    static HoxiWindowStreamCache *inst = nil;
    static dispatch_once_t onceToken;
    dispatch_once(&onceToken, ^{
        inst = [[HoxiWindowStreamCache alloc] init];
    });
    return inst;
}

- (instancetype)init {
    self = [super init];
    if (self) {
        _cond = [[NSCondition alloc] init];
        _sampleQueue = dispatch_queue_create("com.hoxi.computer.capture", DISPATCH_QUEUE_SERIAL);
        _timerQueue = dispatch_queue_create("com.hoxi.computer.capture.idle", DISPATCH_QUEUE_SERIAL);
        _stopped = YES;
    }
    return self;
}

- (void)cancelIdleTimerLocked {
    if (self.idleTimer) {
        dispatch_source_cancel(self.idleTimer);
        self.idleTimer = nil;
    }
}

- (void)armIdleTimerLocked:(uint64_t)gen {
    [self cancelIdleTimerLocked];
    dispatch_source_t timer = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, self.timerQueue);
    dispatch_source_set_timer(
        timer,
        dispatch_time(DISPATCH_TIME_NOW, (int64_t)(kHoxiStreamIdleTTLSec * NSEC_PER_SEC)),
        DISPATCH_TIME_FOREVER,
        (uint64_t)(NSEC_PER_SEC / 2)
    );
    __weak HoxiWindowStreamCache *weakSelf = self;
    dispatch_source_set_event_handler(timer, ^{
        [weakSelf releaseIfGeneration:gen];
    });
    self.idleTimer = timer;
    dispatch_resume(timer);
}

- (SCStream *)detachLocked {
    [self cancelIdleTimerLocked];
    SCStream *old = self.stream;
    self.stream = nil;
    self.windowID = 0;
    self.width = 0;
    self.height = 0;
    self.latestFrameEpochSec = 0;
    self.stopped = YES;
    self.generation++;
    if (self.latestImage) {
        CGImageRelease(self.latestImage);
        self.latestImage = NULL;
    }
    [self.cond broadcast];
    return old;
}

- (void)releaseIfGeneration:(uint64_t)gen {
    [self.cond lock];
    SCStream *old = nil;
    if (self.generation == gen && self.stream != nil) {
        old = [self detachLocked];
    }
    [self.cond unlock];
    if (old) {
        [old stopCaptureWithCompletionHandler:nil];
    }
}

- (void)releaseWindow:(CGWindowID)windowID {
    [self.cond lock];
    SCStream *old = nil;
    if (windowID == 0 || self.windowID == windowID) {
        old = [self detachLocked];
    }
    [self.cond unlock];
    if (old) {
        [old stopCaptureWithCompletionHandler:nil];
    }
}

- (void)stream:(SCStream *)stream didOutputSampleBuffer:(CMSampleBufferRef)buffer ofType:(SCStreamOutputType)type {
    if (type != SCStreamOutputTypeScreen || !CMSampleBufferIsValid(buffer)) {
        return;
    }
    NSArray *attachments = (__bridge NSArray *)CMSampleBufferGetSampleAttachmentsArray(buffer, false);
    NSDictionary *info = attachments.firstObject;
    double frameSec = hoxiFrameEpochSec(info);
    CVPixelBufferRef pixel = CMSampleBufferGetImageBuffer(buffer);
    if (!pixel) {
        NSNumber *statusNum = info[SCStreamFrameInfoStatus];
        if (statusNum && [statusNum integerValue] == SCFrameStatusIdle && frameSec > 0) {
            [self.cond lock];
            if (self.stream == stream && !self.stopped && self.latestImage && frameSec > self.latestFrameEpochSec) {
                self.latestFrameEpochSec = frameSec;
                [self.cond broadcast];
            }
            [self.cond unlock];
        }
        return;
    }
    static CIContext *sharedCtx = nil;
    static dispatch_once_t ctxOnce;
    dispatch_once(&ctxOnce, ^{
        sharedCtx = [CIContext contextWithOptions:nil];
    });
    CIImage *image = [CIImage imageWithCVPixelBuffer:pixel];
    CGImageRef cg = [sharedCtx createCGImage:image fromRect:image.extent];
    if (!cg) {
        return;
    }
    [self.cond lock];
    if (self.stream == stream && !self.stopped) {
        if (self.latestImage) {
            CGImageRelease(self.latestImage);
        }
        self.latestImage = cg;
        self.latestFrameEpochSec = frameSec;
        [self.cond broadcast];
    } else {
        CGImageRelease(cg);
    }
    [self.cond unlock];
}

- (void)stream:(SCStream *)stream didStopWithError:(NSError *)error {
    (void)error;
    [self.cond lock];
    if (self.stream == stream) {
        [self cancelIdleTimerLocked];
        self.stream = nil;
        self.stopped = YES;
        [self.cond broadcast];
    }
    [self.cond unlock];
}

- (CGImageRef)copyFrameLocked:(uint64_t)gen minEpochSec:(double)cutoff timeout:(double)timeout {
    NSDate *deadline = [NSDate dateWithTimeIntervalSinceNow:timeout];
    while (self.generation == gen && !self.stopped) {
        if (self.latestImage && self.latestFrameEpochSec >= cutoff) {
            return CGImageRetain(self.latestImage);
        }
        if (![self.cond waitUntilDate:deadline]) break;
    }
    return NULL;
}

- (NSDictionary *)captureWindow:(CGWindowID)windowID minEpochSec:(double)minEpochSec {
    [self.cond lock];
    uint64_t gen = self.generation;
    [self.cond unlock];
    CGRect currentFrame = CGRectZero;
    BOOL hasCurrentFrame = hoxiWindowCurrentFrame(windowID, &currentFrame);
    NSUInteger wantW = 0, wantH = 0;
    if (hasCurrentFrame) {
        hoxiScaledCaptureSize(currentFrame, &wantW, &wantH);
    }

    // Fast path: reuse warm single-window stream when dimensions still match.
    [self.cond lock];
    if (self.generation != gen) {
        [self.cond unlock];
        return hoxiFailure(@"screen_capture_unavailable");
    }
    if (hasCurrentFrame && self.stream != nil && !self.stopped &&
        self.windowID == windowID && self.width == wantW && self.height == wantH) {
        [self armIdleTimerLocked:gen];
        double wait = minEpochSec > 0 ? kHoxiWarmFreshWaitSec : kHoxiColdStartWaitSec;
        CGImageRef cg = [self copyFrameLocked:gen minEpochSec:minEpochSec timeout:wait];
        [self.cond unlock];
        // A release or timeout must never fall through to a new capture.
        if (!cg) return hoxiFailure(@"screen_capture_timeout");
        return hoxiEncodeCapture(cg, wantW, wantH);
    }
    SCStream *old = [self detachLocked];
    gen = self.generation;
    self.windowID = windowID;
    [self.cond unlock];
    if (old) {
        [old stopCaptureWithCompletionHandler:nil];
    }

    // Cold start a fresh single-window SCStream.
    dispatch_semaphore_t contentReady = dispatch_semaphore_create(0);
    __block SCShareableContent *content = nil;
    [SCShareableContent getShareableContentExcludingDesktopWindows:YES
                                               onScreenWindowsOnly:YES
                                                 completionHandler:^(SCShareableContent *value, NSError *error) {
        (void)error;
        content = value;
        dispatch_semaphore_signal(contentReady);
    }];
    if (dispatch_semaphore_wait(contentReady, dispatch_time(DISPATCH_TIME_NOW, 3 * NSEC_PER_SEC))) {
        return hoxiFailure(@"screen_capture_timeout");
    }
    SCWindow *window = nil;
    for (SCWindow *candidate in content.windows) {
        if (candidate.windowID == windowID) {
            window = candidate;
            break;
        }
    }
    if (!window) {
        return hoxiFailure(@"window_not_capturable");
    }
    NSUInteger width = 0, height = 0;
    hoxiScaledCaptureSize(window.frame, &width, &height);

    SCStreamConfiguration *config = [SCStreamConfiguration new];
    config.width = width;
    config.height = height;
    config.queueDepth = 3;
    config.showsCursor = NO;
    config.capturesAudio = NO;
    if (@available(macOS 14.0, *)) {
        config.ignoreShadowsSingleWindow = YES;
    }
    config.minimumFrameInterval = CMTimeMake(1, 4);
    config.pixelFormat = kCVPixelFormatType_32BGRA;

    SCContentFilter *filter = [[SCContentFilter alloc] initWithDesktopIndependentWindow:window];
    SCStream *stream = [[SCStream alloc] initWithFilter:filter configuration:config delegate:self];
    NSError *error = nil;
    if (![stream addStreamOutput:self type:SCStreamOutputTypeScreen sampleHandlerQueue:self.sampleQueue error:&error]) {
        return hoxiFailure(@"screen_capture_unavailable");
    }

    [self.cond lock];
    // Release invalidates the reservation even during window enumeration.
    // Publish and submit start under the same lock, so stop cannot run first.
    if (self.generation != gen) {
        [self.cond unlock];
        return hoxiFailure(@"screen_capture_unavailable");
    }
    self.stream = stream;
    self.width = width;
    self.height = height;
    self.stopped = NO;
    [self armIdleTimerLocked:gen];

    [stream startCaptureWithCompletionHandler:^(NSError *startErr) {
        // The completion can race a stop while the system is still starting.
        dispatch_async(self.sampleQueue, ^{
            [self.cond lock];
            BOOL current = self.generation == gen && self.stream == stream;
            if (current && startErr) [self detachLocked];
            [self.cond unlock];
            if (!current && !startErr) [stream stopCaptureWithCompletionHandler:nil];
        });
    }];

    CGImageRef cg = [self copyFrameLocked:gen minEpochSec:minEpochSec timeout:kHoxiColdStartWaitSec];
    BOOL shouldDrop = (cg == NULL && self.generation == gen);
    SCStream *dropStream = nil;
    if (shouldDrop) {
        dropStream = [self detachLocked];
    }
    [self.cond unlock];
    if (dropStream) {
        [dropStream stopCaptureWithCompletionHandler:nil];
    }
    if (!cg) {
        return hoxiFailure(@"screen_capture_unavailable");
    }
    return hoxiEncodeCapture(cg, width, height);
}

@end

NSDictionary *hoxiCaptureWindow(CGWindowID windowID, double minCaptureEpochSec) {
    return [[HoxiWindowStreamCache shared] captureWindow:windowID minEpochSec:minCaptureEpochSec];
}

void hoxiReleaseCaptureCache(CGWindowID windowID) {
    [[HoxiWindowStreamCache shared] releaseWindow:windowID];
}
