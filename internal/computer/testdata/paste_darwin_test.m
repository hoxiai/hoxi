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
  NSArray *saved = hoxiSavePasteboardSnapshot(pb);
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
     NSArray *saved2 = hoxiSavePasteboardSnapshot(pb);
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

  // 3. External clipboard change during paste must NOT be overwritten on restore.
  NSArray *saved3 = hoxiSavePasteboardSnapshot(pb);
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
