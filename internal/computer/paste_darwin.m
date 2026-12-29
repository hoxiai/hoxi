//go:build darwin && cgo

#import "platform_darwin_internal.h"
#import <ImageIO/ImageIO.h>
#import <unistd.h>

static const NSUInteger kHoxiMaxClipboardBackupBytes = 32 * 1024 * 1024;
static const unsigned long long kHoxiMaxPasteImageFileBytes = 20ULL * 1024ULL * 1024ULL;
static const int64_t kHoxiMaxPasteImageDim = 16384LL;
static const int64_t kHoxiMaxPasteImagePixels = 64000000LL;
static const CGKeyCode kHoxiMacKeyCodeV = 9;

static BOOL hoxiIsPNGData(NSData *raw) {
 if (raw.length < 8) return NO;
 const unsigned char *b = (const unsigned char *)raw.bytes;
 return b[0] == 0x89 && b[1] == 'P' && b[2] == 'N' && b[3] == 'G' &&
        b[4] == '\r' && b[5] == '\n' && b[6] == 0x1a && b[7] == '\n';
}

static BOOL hoxiImageSourceWithinBounds(CGImageSourceRef src) {
 if (!src) return NO;
 CFDictionaryRef props = CGImageSourceCopyPropertiesAtIndex(src, 0, NULL);
 if (!props) return NO;
 NSNumber *wNum = (__bridge NSNumber *)CFDictionaryGetValue(props, kCGImagePropertyPixelWidth);
 NSNumber *hNum = (__bridge NSNumber *)CFDictionaryGetValue(props, kCGImagePropertyPixelHeight);
 int64_t w = [wNum isKindOfClass:NSNumber.class] ? [wNum longLongValue] : 0;
 int64_t h = [hNum isKindOfClass:NSNumber.class] ? [hNum longLongValue] : 0;
 CFRelease(props);
 if (w <= 0 || h <= 0 || w > kHoxiMaxPasteImageDim || h > kHoxiMaxPasteImageDim) {
  return NO;
 }
 return (w * h) <= kHoxiMaxPasteImagePixels;
}

static NSData *hoxiEncodeImageAsType(CGImageRef cgImg, CFStringRef uti) {
 if (!cgImg || !uti) return nil;
 NSMutableData *out = [NSMutableData data];
 CGImageDestinationRef dest = CGImageDestinationCreateWithData((__bridge CFMutableDataRef)out, uti, 1, NULL);
 if (!dest) return nil;
 CGImageDestinationAddImage(dest, cgImg, NULL);
 BOOL ok = CGImageDestinationFinalize(dest);
 CFRelease(dest);
 return (ok && out.length > 0) ? out : nil;
}

BOOL hoxiPostUnicodeText(pid_t pid, NSString *raw) {
 NSString *normalized = [[raw stringByReplacingOccurrencesOfString:@"\r\n" withString:@"\n"] stringByReplacingOccurrencesOfString:@"\r" withString:@"\n"];
 NSArray<NSString *> *lines = [normalized componentsSeparatedByString:@"\n"];
 for (NSUInteger lineIdx = 0; lineIdx < lines.count; lineIdx++) {
  if (lineIdx > 0) {
   if (!hoxiFrontIs(pid)) return NO;
   hoxiPostKeyToPid(pid, 36, kCGEventFlagMaskShift);
   usleep(5000);
  }
  NSString *line = lines[lineIdx];
  NSUInteger i = 0;
  while (i < line.length) {
   if (!hoxiFrontIs(pid)) return NO;
   NSUInteger length = MIN((NSUInteger)16, line.length - i);
   UniChar chars[16];
   [line getCharacters:chars range:NSMakeRange(i, length)];
   if (length > 1 && chars[length - 1] >= 0xD800 && chars[length - 1] <= 0xDBFF) {
    length--;
   }
   CGEventRef down = CGEventCreateKeyboardEvent(NULL, 0, true);
   CGEventRef up = CGEventCreateKeyboardEvent(NULL, 0, false);
   CGEventSetIntegerValueField(down, kCGEventSourceUserData, HOXI_COMPUTER_SYNTHETIC_EVENT_TAG);
   CGEventSetIntegerValueField(up, kCGEventSourceUserData, HOXI_COMPUTER_SYNTHETIC_EVENT_TAG);
   CGEventSetFlags(down, 0);
   CGEventSetFlags(up, 0);
   CGEventKeyboardSetUnicodeString(down, length, chars);
   CGEventKeyboardSetUnicodeString(up, length, chars);
   CGEventPostToPid(pid, down);
   CGEventPostToPid(pid, up);
   CFRelease(down);
   CFRelease(up);
   i += length;
   if (i < line.length) usleep(3000);
  }
 }
 return YES;
}

NSArray<NSDictionary<NSPasteboardType, NSData *> *> *hoxiSavePasteboardSnapshotWithLimit(NSPasteboard *pb, NSUInteger maxBytes, BOOL *completeOut) {
 if (completeOut) *completeOut = YES;
 if (!pb) return @[];
 NSMutableArray<NSDictionary<NSPasteboardType, NSData *> *> *snapshot = [NSMutableArray array];
 NSUInteger totalBytes = 0;
 for (NSPasteboardItem *item in pb.pasteboardItems) {
  NSMutableDictionary<NSPasteboardType, NSData *> *entry = [NSMutableDictionary dictionary];
  for (NSPasteboardType type in item.types) {
   if (![type isKindOfClass:NSString.class] || !type.length) continue;
   NSData *data = [item dataForType:type];
   if (!data) continue;
   if (data.length > maxBytes || totalBytes > maxBytes - data.length) {
    if (completeOut) *completeOut = NO;
    return nil;
   }
   entry[type] = [data copy];
   totalBytes += data.length;
  }
  if (entry.count > 0) [snapshot addObject:entry];
 }
 return snapshot;
}

NSArray<NSDictionary<NSPasteboardType, NSData *> *> *hoxiSavePasteboardSnapshot(NSPasteboard *pb, BOOL *completeOut) {
 return hoxiSavePasteboardSnapshotWithLimit(pb, kHoxiMaxClipboardBackupBytes, completeOut);
}

BOOL hoxiRestorePasteboardSnapshot(NSPasteboard *pb, NSArray<NSDictionary<NSPasteboardType, NSData *> *> *snapshot, NSInteger expectedChangeCount) {
 if (!pb) return NO;
 if (pb.changeCount != expectedChangeCount) {
  // User or another process updated the clipboard while we were pasting; never clobber it.
  return NO;
 }
 [pb clearContents];
 if (!snapshot.count) return YES;
 NSMutableArray<NSPasteboardItem *> *items = [NSMutableArray arrayWithCapacity:snapshot.count];
 for (NSDictionary<NSPasteboardType, NSData *> *entry in snapshot) {
  NSPasteboardItem *item = [[NSPasteboardItem alloc] init];
  for (NSPasteboardType type in entry) {
   [item setData:entry[type] forType:type];
  }
  [items addObject:item];
 }
 return [pb writeObjects:items];
}

NSInteger hoxiWritePasteText(NSPasteboard *pb, NSString *text) {
 if (!pb || ![text isKindOfClass:NSString.class]) return -1;
 NSString *normalized = [[text stringByReplacingOccurrencesOfString:@"\r\n" withString:@"\n"] stringByReplacingOccurrencesOfString:@"\r" withString:@"\n"];
 [pb clearContents];
 if (![pb setString:normalized forType:NSPasteboardTypeString]) return -1;
 return pb.changeCount;
}

NSPasteboardItem *hoxiPreparePasteImageItem(NSString *filePath) {
 if (![filePath isKindOfClass:NSString.class] || !filePath.length) return nil;
 NSDictionary<NSFileAttributeKey, id> *attrs = [[NSFileManager defaultManager] attributesOfItemAtPath:filePath error:nil];
 unsigned long long fsize = [attrs fileSize];
 if (fsize == 0 || fsize > kHoxiMaxPasteImageFileBytes) return nil;
 NSData *raw = [NSData dataWithContentsOfFile:filePath];
 if (!raw.length) return nil;
 CGImageSourceRef src = CGImageSourceCreateWithData((__bridge CFDataRef)raw, NULL);
 if (!src) return nil;
 if (!hoxiImageSourceWithinBounds(src)) {
  CFRelease(src);
  return nil;
 }
 CGImageRef cgImg = CGImageSourceCreateImageAtIndex(src, 0, NULL);
 CFRelease(src);
 if (!cgImg) return nil;
 size_t decodedW = CGImageGetWidth(cgImg);
 size_t decodedH = CGImageGetHeight(cgImg);
 if (decodedW == 0 || decodedH == 0 ||
     (int64_t)decodedW > kHoxiMaxPasteImageDim || (int64_t)decodedH > kHoxiMaxPasteImageDim ||
     ((int64_t)decodedW * (int64_t)decodedH) > kHoxiMaxPasteImagePixels) {
  CGImageRelease(cgImg);
  return nil;
 }
 NSData *png = hoxiIsPNGData(raw) ? raw : hoxiEncodeImageAsType(cgImg, CFSTR("public.png"));
 NSData *tiff = hoxiEncodeImageAsType(cgImg, CFSTR("public.tiff"));
 CGImageRelease(cgImg);
 if (!png.length && !tiff.length) return nil;
 NSURL *fileURL = [NSURL fileURLWithPath:filePath];
 NSPasteboardItem *item = [[NSPasteboardItem alloc] init];
 if (png.length) [item setData:png forType:NSPasteboardTypePNG];
 if (tiff.length) [item setData:tiff forType:NSPasteboardTypeTIFF];
 if (fileURL.absoluteString.length) {
  [item setString:fileURL.absoluteString forType:NSPasteboardTypeFileURL];
 }
 return item;
}

NSInteger hoxiWritePasteItem(NSPasteboard *pb, NSPasteboardItem *item) {
 if (!pb || !item) return -1;
 [pb clearContents];
 if (![pb writeObjects:@[item]]) return -1;
 return pb.changeCount;
}

NSInteger hoxiWritePasteImageFile(NSPasteboard *pb, NSString *filePath) {
 if (!pb) return -1;
 NSPasteboardItem *item = hoxiPreparePasteImageItem(filePath);
 if (!item) return -1;
 return hoxiWritePasteItem(pb, item);
}

NSDictionary *hoxiPasteToPasteboard(NSPasteboard *pb, pid_t pid, NSString *text, NSString *imagePath) {
 BOOL isImage = [imagePath isKindOfClass:NSString.class] && imagePath.length > 0;
 NSPasteboardItem *preparedItem = nil;
 if (isImage) {
  // Decode and encode image BEFORE snapshotting pb to eliminate the race window.
  preparedItem = hoxiPreparePasteImageItem(imagePath);
  if (!preparedItem) {
   return hoxiFailure(@"clipboard_image_load_failed");
  }
 }
 BOOL complete = NO;
 NSArray<NSDictionary<NSPasteboardType, NSData *> *> *saved = hoxiSavePasteboardSnapshot(pb, &complete);
 if (!complete) {
  return hoxiFailure(@"clipboard_backup_too_large");
 }
 NSInteger expectedChangeCount = -1;
 if (isImage) {
  expectedChangeCount = hoxiWritePasteItem(pb, preparedItem);
 } else {
  expectedChangeCount = hoxiWritePasteText(pb, [text isKindOfClass:NSString.class] ? text : @"");
 }
 if (expectedChangeCount < 0) {
  // [pb clearContents] already ran; restore saved snapshot using current changeCount.
  hoxiRestorePasteboardSnapshot(pb, saved, pb.changeCount);
  return hoxiFailure(isImage ? @"clipboard_image_load_failed" : @"clipboard_write_failed");
 }
 if (!hoxiFrontIs(pid)) {
  hoxiRestorePasteboardSnapshot(pb, saved, expectedChangeCount);
  return hoxiFailure(@"target_app_changed");
 }
 hoxiPostKeyToPid(pid, kHoxiMacKeyCodeV, kCGEventFlagMaskCommand);
 // Give AppKit / Qt / Electron apps enough time to read NSPasteboard asynchronously.
 usleep(180000);
 hoxiRestorePasteboardSnapshot(pb, saved, expectedChangeCount);
 return @{};
}

NSDictionary *hoxiPasteForeground(pid_t pid, NSString *text, NSString *imagePath) {
 return hoxiPasteToPasteboard([NSPasteboard generalPasteboard], pid, text, imagePath);
}
