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

  // 2. Write real PNG image file -> verify PNG + FileURL types -> restore original clipboard.
  NSString *tmpPath = [NSTemporaryDirectory() stringByAppendingPathComponent:[NSString stringWithFormat:@"hoxi-paste-test-%u.png", arc4random()]];
  NSBitmapImageRep *rep = [[NSBitmapImageRep alloc]
   initWithBitmapDataPlanes:NULL pixelsWide:8 pixelsHigh:8 bitsPerSample:8 samplesPerPixel:4
   hasAlpha:YES isPlanar:NO colorSpaceName:NSCalibratedRGBColorSpace bytesPerRow:0 bitsPerPixel:0];
  NSData *pngBytes = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
  if (![pngBytes writeToFile:tmpPath atomically:YES]) fail("write temp png failed");

  NSArray *saved2 = hoxiSavePasteboardSnapshot(pb);
  NSInteger imgCC = hoxiWritePasteImageFile(pb, tmpPath);
  if (imgCC < 0) fail("hoxiWritePasteImageFile failed");
  NSData *pbPNG = [pb dataForType:NSPasteboardTypePNG];
  NSString *pbURL = [pb stringForType:NSPasteboardTypeFileURL];
  if (!pbPNG.length) fail("pasteboard missing PNG data");
  if (!pbURL.length || ![pbURL hasPrefix:@"file://"]) fail("pasteboard missing file URL");
  if (!hoxiRestorePasteboardSnapshot(pb, saved2, imgCC)) fail("restore after image paste failed");
  if (![[pb stringForType:NSPasteboardTypeString] isEqualToString:@"developer original text"]) {
   fail("original string not restored after image paste");
  }
  [[NSFileManager defaultManager] removeItemAtPath:tmpPath error:nil];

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
