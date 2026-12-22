// Exercise the actual cache with synthetic frames. No WindowServer or capture permissions.
#import "platform_darwin_internal.h"
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <assert.h>

NSDictionary *hoxiFailure(NSString *message) { return @{@"error": message}; }
static BOOL releaseDuringLookup, releaseDuringFrameCheck;
static int starts, stops;
static void publishFrame(void);

static CFArrayRef mockInfo(CGWindowListOption options, CGWindowID wid) {
    if (releaseDuringFrameCheck) hoxiReleaseCaptureCache(wid);
    NSDictionary *frame = CFBridgingRelease(CGRectCreateDictionaryRepresentation(CGRectMake(0, 0, 8, 8)));
    return (CFArrayRef)CFBridgingRetain(@[@{(id)kCGWindowBounds: frame}]);
}

@interface MockWindow : NSObject
@end
@implementation MockWindow
- (CGWindowID)windowID { return 1; }
- (CGRect)frame { return CGRectMake(0, 0, 8, 8); }
@end

@interface MockContent : NSObject
@end
@implementation MockContent
+ (void)getShareableContentExcludingDesktopWindows:(BOOL)d onScreenWindowsOnly:(BOOL)w
                                completionHandler:(void (^)(MockContent *, NSError *))callback {
    if (releaseDuringLookup) hoxiReleaseCaptureCache(0);
    callback([MockContent new], nil);
}
- (NSArray *)windows { return @[[MockWindow new]]; }
@end

@interface MockFilter : NSObject
@end
@implementation MockFilter
- (id)initWithDesktopIndependentWindow:(id)window { return [super init]; }
@end

@interface MockStream : NSObject
@end
@implementation MockStream
- (id)initWithFilter:(id)filter configuration:(id)cfg delegate:(id)delegate { return [super init]; }
- (BOOL)addStreamOutput:(id)output type:(SCStreamOutputType)type
     sampleHandlerQueue:(dispatch_queue_t)queue error:(NSError **)error { return YES; }
- (void)startCaptureWithCompletionHandler:(void (^)(NSError *))fn {
    starts++;
    publishFrame();
    fn(nil);
}
- (void)stopCaptureWithCompletionHandler:(void (^)(NSError *))fn { stops++; }
@end

#define CGWindowListCopyWindowInfo mockInfo
#define SCShareableContent MockContent
#define SCStream MockStream
#define SCContentFilter MockFilter
#define SCWindow MockWindow
#import "stream_cache_darwin.m"

static void publishFrame(void) {
    CGColorSpaceRef cs = CGColorSpaceCreateDeviceRGB();
    CGContextRef ctx = CGBitmapContextCreate(NULL, 8, 8, 8, 0, cs, (CGBitmapInfo)kCGImageAlphaPremultipliedLast);
    HoxiWindowStreamCache *cache = [HoxiWindowStreamCache shared];
    cache.latestImage = CGBitmapContextCreateImage(ctx);
    cache.latestFrameEpochSec = 100;
    CGContextRelease(ctx);
    CGColorSpaceRelease(cs);
}

int main(void) {
    @autoreleasepool {
        assert(hoxiFrameEpochSec(@{}) == 0);
        uint64_t delay = CMClockConvertHostTimeToSystemUnits(CMTimeMake(2, 1));
        uint64_t old = mach_absolute_time() - delay;
        double epoch = hoxiFrameEpochSec(@{SCStreamFrameInfoDisplayTime: @(old)});
        assert(epoch > 0 && epoch < NSDate.date.timeIntervalSince1970 - 1);
        releaseDuringLookup = YES;
        assert(hoxiCaptureWindow(1, 0)[@"error"]);
        assert(starts == 0 && ![HoxiWindowStreamCache shared].stream);
        releaseDuringLookup = NO;
        assert(hoxiCaptureWindow(1, 90)[@"image"]);
        dispatch_sync([HoxiWindowStreamCache shared].sampleQueue, ^{});
        assert(hoxiCaptureWindow(1, 100)[@"image"]);
        assert(starts == 1);
        NSDictionary *stale = hoxiCaptureWindow(1, 101);
        assert(stale[@"error"] && !stale[@"image"]);
        [HoxiWindowStreamCache shared].latestFrameEpochSec = 102;
        assert(hoxiCaptureWindow(1, 101)[@"image"]);
        releaseDuringFrameCheck = YES;
        assert(hoxiCaptureWindow(1, 0)[@"error"]);
        assert(starts == 1 && stops == 1 && ![HoxiWindowStreamCache shared].stream);
        releaseDuringFrameCheck = NO;
        // The first frame on a newly created stream must also pass the cutoff.
        assert(hoxiCaptureWindow(1, 101)[@"error"]);
        assert(starts == 2 && stops == 2);
    }
    return 0;
}
