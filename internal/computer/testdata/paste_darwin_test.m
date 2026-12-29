#import <Cocoa/Cocoa.h>
#import <ApplicationServices/ApplicationServices.h>
#import <stdio.h>
#import <stdlib.h>

#import "../platform_darwin_internal.h"

// Stubs required when linking paste_darwin.m standalone for pure pasteboard unit tests.
NSDictionary *hoxiFailure(NSString *message) { return @{ @"error": message ?: @"error" }; }
BOOL hoxiFrontIs(pid_t pid) { (void)pid; return YES; }
void hoxiPostKeyToPid(pid_t pid, CGKeyCode code, CGEventFlags eventFlags) {
 (void)pid; (void)code; (void)eventFlags;
}

#import "../paste_darwin.m"

static void fail(const char *msg) {
 fprintf(stderr, "FAIL: %s\n", msg);
 exit(1);
}

// Forwarding proxy that simulates a setString:forType: failure AFTER clearContents
// has already wiped the pasteboard, verifying hoxiPasteToPasteboard restores saved data.
@interface HoxiFailingPasteboardProxy : NSProxy
@property (nonatomic, strong) NSPasteboard *target;
@property (nonatomic, assign) BOOL failNextSetString;
- (instancetype)initWithTarget:(NSPasteboard *)target;
@end

@implementation HoxiFailingPasteboardProxy
- (instancetype)initWithTarget:(NSPasteboard *)target {
 _target = target;
 _failNextSetString = YES;
 return self;
}
- (BOOL)setString:(NSString *)string forType:(NSPasteboardType)dataType {
 if (_failNextSetString) {
  _failNextSetString = NO;
  return NO;
 }
 return [_target setString:string forType:dataType];
}
- (NSMethodSignature *)methodSignatureForSelector:(SEL)sel {
 return [_target methodSignatureForSelector:sel];
}
- (void)forwardInvocation:(NSInvocation *)invocation {
 [invocation invokeWithTarget:_target];
}
@end

static NSData *makeRealBombPNG(NSInteger width, NSInteger height, BOOL oneBit) {
 NSBitmapImageRep *rep = [[NSBitmapImageRep alloc]
  initWithBitmapDataPlanes:NULL
                pixelsWide:width
                pixelsHigh:height
             bitsPerSample:oneBit ? 1 : 8
           samplesPerPixel:oneBit ? 1 : 4
                  hasAlpha:!oneBit
                  isPlanar:NO
            colorSpaceName:oneBit ? NSCalibratedWhiteColorSpace : NSCalibratedRGBColorSpace
               bytesPerRow:0
              bitsPerPixel:0];
 if (!rep) return nil;
 memset(rep.bitmapData, 0, (size_t)rep.bytesPerRow * (size_t)height);
 return [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
}

int main(void) {
 @autoreleasepool {
  // Use an isolated temporary pasteboard so we never touch the developer's live clipboard.
  NSPasteboard *pb = [NSPasteboard pasteboardWithUniqueName];
  if (!pb) fail("could not allocate unique pasteboard");

  // Seed original multi-type clipboard item.
  NSPasteboardItem *orig = [[NSPasteboardItem alloc] init];
  [orig setString:@"developer original text" forType:NSPasteboardTypeString];
  [orig setData:[@"<b>orig</b>" dataUsingEncoding:NSUTF8StringEncoding] forType:NSPasteboardTypeHTML];
  [pb clearContents];
  if (![pb writeObjects:@[orig]]) fail("seed original pasteboard failed");

  // 1. Save -> write CJK text -> restore verifies exact multi-type round-trip.
  BOOL complete = NO;
  NSArray *saved = hoxiSavePasteboardSnapshot(pb, &complete);
  if (!complete || !saved) fail("hoxiSavePasteboardSnapshot unexpectedly failed");
  NSInteger cc = hoxiWritePasteText(pb, @"你好，明天下午三点确认报价单\r\n附详细清单");
  if (cc < 0) fail("hoxiWritePasteText failed");
  NSString *written = [pb stringForType:NSPasteboardTypeString];
  if (![written isEqualToString:@"你好，明天下午三点确认报价单\n附详细清单"]) {
   fail("written text mismatch or CRLF not normalized");
  }
  if (!hoxiRestorePasteboardSnapshot(pb, saved, cc)) fail("restore after text paste failed");
  if (![[pb stringForType:NSPasteboardTypeString] isEqualToString:@"developer original text"]) {
   fail("original string not restored after text paste");
  }
  NSData *restoredHTML = [pb dataForType:NSPasteboardTypeHTML];
  if (![[[NSString alloc] initWithData:restoredHTML encoding:NSUTF8StringEncoding] isEqualToString:@"<b>orig</b>"]) {
   fail("original HTML type not restored");
  }

  // 2. Write real PNG & JPEG image files from a background pthread (matching Go worker threads).
  NSString *tmpPNG = [NSTemporaryDirectory() stringByAppendingPathComponent:[NSString stringWithFormat:@"hoxi-paste-test-%u.png", arc4random()]];
  NSString *tmpJPG = [NSTemporaryDirectory() stringByAppendingPathComponent:[NSString stringWithFormat:@"hoxi-paste-test-%u.jpg", arc4random()]];
  NSBitmapImageRep *rep = [[NSBitmapImageRep alloc]
   initWithBitmapDataPlanes:NULL pixelsWide:8 pixelsHigh:8 bitsPerSample:8 samplesPerPixel:4
   hasAlpha:YES isPlanar:NO colorSpaceName:NSCalibratedRGBColorSpace bytesPerRow:0 bitsPerPixel:0];
  NSData *pngBytes = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
  NSData *jpgBytes = [rep representationUsingType:NSBitmapImageFileTypeJPEG properties:@{}];
  if (![pngBytes writeToFile:tmpPNG atomically:YES]) fail("write temp png failed");
  if (![jpgBytes writeToFile:tmpJPG atomically:YES]) fail("write temp jpg failed");

  dispatch_semaphore_t sem = dispatch_semaphore_create(0);
  __block const char *bgErr = NULL;
  dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
   @autoreleasepool {
    for (NSString *imgPath in @[tmpPNG, tmpJPG]) {
     BOOL bgComplete = NO;
     NSArray *saved2 = hoxiSavePasteboardSnapshot(pb, &bgComplete);
     if (!bgComplete) { bgErr = "snapshot incomplete on background thread"; break; }
     NSInteger imgCC = hoxiWritePasteImageFile(pb, imgPath);
     if (imgCC < 0) { bgErr = "hoxiWritePasteImageFile failed on background thread"; break; }
     NSData *pbPNG = [pb dataForType:NSPasteboardTypePNG];
     NSData *pbTIFF = [pb dataForType:NSPasteboardTypeTIFF];
     NSString *pbURL = [pb stringForType:NSPasteboardTypeFileURL];
     if (!pbPNG.length || !pbTIFF.length) { bgErr = "pasteboard missing PNG or TIFF data"; break; }
     if (!pbURL.length || ![pbURL hasPrefix:@"file://"]) { bgErr = "pasteboard missing file URL"; break; }
     if (!hoxiRestorePasteboardSnapshot(pb, saved2, imgCC)) { bgErr = "restore after image paste failed"; break; }
     if (![[pb stringForType:NSPasteboardTypeString] isEqualToString:@"developer original text"]) {
      bgErr = "original string not restored after image paste";
      break;
     }
    }
    dispatch_semaphore_signal(sem);
   }
  });
  if (dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, 10LL * NSEC_PER_SEC)) != 0) {
   fail("background paste test timed out");
  }
  [[NSFileManager defaultManager] removeItemAtPath:tmpPNG error:nil];
  [[NSFileManager defaultManager] removeItemAtPath:tmpJPG error:nil];
  if (bgErr) fail(bgErr);

  // 3. Decompression bomb PNG (>16384px side or >64MP total) is rejected BEFORE touching pb.
  NSData *bombData = makeRealBombPNG(16385, 1, NO);
  NSData *bombPixelsData = makeRealBombPNG(9000, 9000, YES);
  if (!bombData.length || !bombPixelsData.length) fail("failed to synthesize test bomb PNGs");
  CGImageSourceRef bombSrc = CGImageSourceCreateWithData((__bridge CFDataRef)bombData, NULL);
  if (!bombSrc) fail("bomb PNG CGImageSourceCreateWithData failed");
  CFDictionaryRef bombProps = CGImageSourceCopyPropertiesAtIndex(bombSrc, 0, NULL);
  NSNumber *bombW = bombProps ? (__bridge NSNumber *)CFDictionaryGetValue(bombProps, kCGImagePropertyPixelWidth) : nil;
  if (![bombW isKindOfClass:NSNumber.class] || [bombW longLongValue] != 16385LL) {
   fail("expected ImageIO to parse bomb PNG width=16385 before dimension rejection");
  }
  if (bombProps) CFRelease(bombProps);
  if (hoxiImageSourceWithinBounds(bombSrc)) fail("hoxiImageSourceWithinBounds must reject 16385x1");
  CFRelease(bombSrc);

  CGImageSourceRef bombPxSrc = CGImageSourceCreateWithData((__bridge CFDataRef)bombPixelsData, NULL);
  if (!bombPxSrc) fail("bomb pixels PNG CGImageSourceCreateWithData failed");
  if (hoxiImageSourceWithinBounds(bombPxSrc)) fail("hoxiImageSourceWithinBounds must reject 9000x9000");
  CFRelease(bombPxSrc);

  NSString *bombPNG = [NSTemporaryDirectory() stringByAppendingPathComponent:[NSString stringWithFormat:@"hoxi-bomb-%u.png", arc4random()]];
  NSString *bombPixelsPNG = [NSTemporaryDirectory() stringByAppendingPathComponent:[NSString stringWithFormat:@"hoxi-bomb-px-%u.png", arc4random()]];
  if (![bombData writeToFile:bombPNG atomically:YES]) fail("write bomb png failed");
  if (![bombPixelsData writeToFile:bombPixelsPNG atomically:YES]) fail("write bomb pixels png failed");
  NSInteger beforeBombCC = pb.changeCount;
  for (NSString *badPath in @[bombPNG, bombPixelsPNG]) {
   NSDictionary *res = hoxiPasteToPasteboard(pb, 1, @"", badPath);
   if (![res[@"error"] isEqualToString:@"clipboard_image_load_failed"]) {
    fail("oversized pixel dimensions PNG must fail with clipboard_image_load_failed");
   }
   if (pb.changeCount != beforeBombCC) {
    fail("rejected image must not touch pasteboard changeCount");
   }
   if (![[pb stringForType:NSPasteboardTypeString] isEqualToString:@"developer original text"]) {
    fail("rejected image clobbered pasteboard");
   }
  }
  [[NSFileManager defaultManager] removeItemAtPath:bombPNG error:nil];
  [[NSFileManager defaultManager] removeItemAtPath:bombPixelsPNG error:nil];

  // 4. Write failure AFTER [pb clearContents] restores saved snapshot cleanly.
  HoxiFailingPasteboardProxy *failProxy = [[HoxiFailingPasteboardProxy alloc] initWithTarget:pb];
  NSDictionary *writeFailRes = hoxiPasteToPasteboard((NSPasteboard *)failProxy, 1, @"should fail", nil);
  if (![writeFailRes[@"error"] isEqualToString:@"clipboard_write_failed"]) {
   fail("simulated setString failure must return clipboard_write_failed");
  }
  if (![[pb stringForType:NSPasteboardTypeString] isEqualToString:@"developer original text"]) {
   fail("original string not restored after post-clearContents write failure");
  }
  NSData *afterFailHTML = [pb dataForType:NSPasteboardTypeHTML];
  if (![[[NSString alloc] initWithData:afterFailHTML encoding:NSUTF8StringEncoding] isEqualToString:@"<b>orig</b>"]) {
   fail("original HTML not restored after post-clearContents write failure");
  }

  // 5. Clipboard exceeding kHoxiMaxClipboardBackupBytes (32 MiB) refuses WITHOUT touching pb.
  NSPasteboard *bigPB = [NSPasteboard pasteboardWithUniqueName];
  if (!bigPB) fail("could not allocate big unique pasteboard");
  NSMutableData *bigData = [NSMutableData dataWithLength:(33 * 1024 * 1024)];
  ((unsigned char *)bigData.mutableBytes)[0] = 0xAB;
  NSPasteboardItem *bigItem = [[NSPasteboardItem alloc] init];
  [bigItem setData:bigData forType:@"public.data"];
  [bigPB clearContents];
  if (![bigPB writeObjects:@[bigItem]]) fail("seed 33MiB pasteboard failed");
  NSInteger bigCC = bigPB.changeCount;
  BOOL bigComplete = YES;
  NSArray *bigSaved = hoxiSavePasteboardSnapshot(bigPB, &bigComplete);
  if (bigComplete || bigSaved != nil) {
   fail("hoxiSavePasteboardSnapshot must report incomplete for >32MiB clipboard");
  }
  NSDictionary *bigRes = hoxiPasteToPasteboard(bigPB, 1, @"small paste", nil);
  if (![bigRes[@"error"] isEqualToString:@"clipboard_backup_too_large"]) {
   fail("oversized clipboard must fail with clipboard_backup_too_large");
  }
  if (bigPB.changeCount != bigCC) {
   fail("oversized clipboard refusal must not touch pasteboard");
  }
  NSData *stillThere = [bigPB dataForType:@"public.data"];
  if (stillThere.length != (33 * 1024 * 1024) || ((const unsigned char *)stillThere.bytes)[0] != 0xAB) {
   fail("oversized clipboard data was lost");
  }
  [bigPB releaseGlobally];

  // 6. External clipboard change during paste must NOT be overwritten on restore.
  BOOL c3 = NO;
  NSArray *saved3 = hoxiSavePasteboardSnapshot(pb, &c3);
  if (!c3) fail("snapshot 3 unexpectedly incomplete");
  NSInteger pasteCC = hoxiWritePasteText(pb, @"temporary paste");
  [pb clearContents];
  [pb setString:@"user copied something new" forType:NSPasteboardTypeString];
  if (hoxiRestorePasteboardSnapshot(pb, saved3, pasteCC)) {
   fail("restore should refuse when changeCount advanced externally");
  }
  if (![[pb stringForType:NSPasteboardTypeString] isEqualToString:@"user copied something new"]) {
   fail("user new clipboard content was clobbered");
  }

  [pb releaseGlobally];
  printf("PASS: paste_darwin_test\n");
  return 0;
 }
}
