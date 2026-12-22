//go:build darwin && cgo

#import "platform_darwin_internal.h"
#import <Vision/Vision.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <ImageIO/ImageIO.h>
#import <math.h>

NSDictionary *hoxiOCRRecognize(NSDictionary *payload) {
 NSString *b64 = [payload[@"image"] isKindOfClass:NSString.class] ? payload[@"image"] : @"";
 double winW = [payload[@"windowWidth"] doubleValue];
 double winH = [payload[@"windowHeight"] doubleValue];
 if (!b64.length || winW <= 0 || winH <= 0) {
  return @{ @"boxes": @[] };
 }
 NSData *data = [[NSData alloc] initWithBase64EncodedString:b64 options:0];
 if (!data.length) {
  return @{ @"boxes": @[] };
 }
 CGImageSourceRef src = CGImageSourceCreateWithData((__bridge CFDataRef)data, NULL);
 if (!src) {
  return @{ @"boxes": @[] };
 }
 CGImageRef img = CGImageSourceCreateImageAtIndex(src, 0, NULL);
 CFRelease(src);
 if (!img) {
  return @{ @"boxes": @[] };
 }

 NSMutableArray *boxes = [NSMutableArray array];
 VNRecognizeTextRequest *req = [[VNRecognizeTextRequest alloc] init];
 req.recognitionLevel = VNRequestTextRecognitionLevelAccurate;
 req.usesLanguageCorrection = YES;
 req.recognitionLanguages = @[@"zh-Hans", @"zh-Hant", @"en-US"];
 if (@available(macOS 13.0, *)) {
  req.automaticallyDetectsLanguage = YES;
 }

 VNImageRequestHandler *handler = [[VNImageRequestHandler alloc] initWithCGImage:img options:@{}];
 NSError *err = nil;
 BOOL ok = [handler performRequests:@[req] error:&err];
 CGImageRelease(img);
 if (!ok) {
  return @{ @"boxes": @[] };
 }

 for (VNRecognizedTextObservation *obs in req.results) {
  if (boxes.count >= 150) break;
  VNRecognizedText *top = [[obs topCandidates:1] firstObject];
  if (!top) continue;
  NSString *text = [top.string stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
  if (!text.length) continue;
  CGRect bb = obs.boundingBox;
  // Vision boundingBox uses bottom-left normalized [0..1] coordinates.
  double x = bb.origin.x * winW;
  double y = (1.0 - bb.origin.y - bb.size.height) * winH;
  double w = bb.size.width * winW;
  double h = bb.size.height * winH;
  if (w < 2.0 || h < 2.0) continue;
  [boxes addObject:@{
   @"text": hoxiSafeSubstrPrefix(text, 256),
   @"confidence": @(top.confidence),
   @"bounds": @{ @"x": @(x), @"y": @(y), @"width": @(w), @"height": @(h) },
  }];
 }
 return @{ @"boxes": boxes };
}

NSDictionary *hoxiCaptureWindowRegion(NSDictionary *payload) {
 if (!CGPreflightScreenCaptureAccess()) {
  CGRequestScreenCaptureAccess();
  return hoxiFailure(@"screen_recording_permission_required");
 }
 CGWindowID windowID = (CGWindowID)[payload[@"windowID"] longLongValue];
 NSDictionary *reg = payload[@"region"];
 if (!windowID || ![reg isKindOfClass:NSDictionary.class]) {
  return hoxiFailure(@"invalid_region");
 }
 double rx = [reg[@"x"] doubleValue];
 double ry = [reg[@"y"] doubleValue];
 double rw = [reg[@"width"] doubleValue];
 double rh = [reg[@"height"] doubleValue];
 if (rw < 4.0 || rh < 4.0) {
  return hoxiFailure(@"invalid_region");
 }

 if (@available(macOS 14.0, *)) {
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

  SCContentFilter *filter = [[SCContentFilter alloc] initWithDesktopIndependentWindow:window];
  CGFloat scale = filter.pointPixelScale;
  if (scale < 1.0) scale = 1.0;
  CGRect winFrame = window.frame;
  if (winFrame.size.width < 1.0 || winFrame.size.height < 1.0) {
   return hoxiFailure(@"window_not_capturable");
  }
  // Capture full window at native Retina scale (capped at 3200px) and crop in
  // CoreGraphics to avoid ScreenCaptureKit's single-window sourceRect quirk.
  double capScale = fmin((double)scale, 3200.0 / fmax(winFrame.size.width, winFrame.size.height));
  NSUInteger fullW = MAX((NSUInteger)1, (NSUInteger)llround(winFrame.size.width * capScale));
  NSUInteger fullH = MAX((NSUInteger)1, (NSUInteger)llround(winFrame.size.height * capScale));

  SCStreamConfiguration *config = [SCStreamConfiguration new];
  config.width = fullW;
  config.height = fullH;
  config.showsCursor = NO;
  config.capturesAudio = NO;
  config.ignoreShadowsSingleWindow = YES;
  config.pixelFormat = kCVPixelFormatType_32BGRA;

  dispatch_semaphore_t shotReady = dispatch_semaphore_create(0);
  NSLock *shotLock = [NSLock new];
  __block BOOL timedOut = NO;
  __block CGImageRef captured = NULL;
  __block NSString *shotErr = nil;
  [SCScreenshotManager captureImageWithFilter:filter configuration:config completionHandler:^(CGImageRef image, NSError *error) {
   [shotLock lock];
   if (!timedOut) {
    if (!error && image) {
     captured = CGImageRetain(image);
    } else if (error) {
     shotErr = error.localizedDescription;
    }
   }
   [shotLock unlock];
   dispatch_semaphore_signal(shotReady);
  }];
  BOOL waitedTimeout = dispatch_semaphore_wait(shotReady, dispatch_time(DISPATCH_TIME_NOW, 3 * NSEC_PER_SEC)) != 0;
  [shotLock lock];
  if (waitedTimeout) {
   timedOut = YES;
  }
  CGImageRef localCaptured = captured;
  captured = NULL;
  NSString *localErr = shotErr;
  shotErr = nil;
  [shotLock unlock];
  if (waitedTimeout || !localCaptured) {
   if (localCaptured) CGImageRelease(localCaptured);
   return hoxiFailure(localErr.length ? [NSString stringWithFormat:@"region_capture_unavailable: %@", localErr] : @"region_capture_unavailable");
  }
  captured = localCaptured;
  size_t imgW = CGImageGetWidth(captured);
  size_t imgH = CGImageGetHeight(captured);
  double sx = (double)imgW / winFrame.size.width;
  double sy = (double)imgH / winFrame.size.height;
  CGRect cropRect = CGRectIntegral(CGRectMake(rx * sx, ry * sy, rw * sx, rh * sy));
  cropRect = CGRectIntersection(cropRect, CGRectMake(0, 0, (double)imgW, (double)imgH));
  if (CGRectIsEmpty(cropRect) || cropRect.size.width < 1 || cropRect.size.height < 1) {
   CGImageRelease(captured);
   return hoxiFailure(@"invalid_region");
  }
  CGImageRef cropped = CGImageCreateWithImageInRect(captured, cropRect);
  CGImageRelease(captured);
  if (!cropped) {
   return hoxiFailure(@"region_capture_unavailable");
  }
  // Cap cropped long edge to 1600px if zoomed region was very large at 2x Retina.
  size_t outW = CGImageGetWidth(cropped);
  size_t outH = CGImageGetHeight(cropped);
  if (outW > 1600 || outH > 1600) {
   double down = 1600.0 / (double)MAX(outW, outH);
   size_t nw = MAX((size_t)1, (size_t)llround((double)outW * down));
   size_t nh = MAX((size_t)1, (size_t)llround((double)outH * down));
   CGColorSpaceRef cs = CGColorSpaceCreateDeviceRGB();
   CGContextRef cgCtx = CGBitmapContextCreate(NULL, nw, nh, 8, 0, cs, (CGBitmapInfo)kCGImageAlphaPremultipliedLast);
   CGColorSpaceRelease(cs);
   if (cgCtx) {
    CGContextSetInterpolationQuality(cgCtx, kCGInterpolationHigh);
    CGContextDrawImage(cgCtx, CGRectMake(0, 0, nw, nh), cropped);
    CGImageRef resized = CGBitmapContextCreateImage(cgCtx);
    CGContextRelease(cgCtx);
    if (resized) {
     CGImageRelease(cropped);
     cropped = resized;
     outW = nw;
     outH = nh;
    }
   }
  }
  NSMutableData *jpeg = [NSMutableData data];
  CGImageDestinationRef dest = CGImageDestinationCreateWithData((__bridge CFMutableDataRef)jpeg, CFSTR("public.jpeg"), 1, NULL);
  BOOL ok = NO;
  if (dest) {
   CGImageDestinationAddImage(dest, cropped, (__bridge CFDictionaryRef)@{
    (id)kCGImageDestinationLossyCompressionQuality: @0.86,
   });
   ok = CGImageDestinationFinalize(dest);
   CFRelease(dest);
  }
  CGImageRelease(cropped);
  if (!ok || !jpeg.length) {
   return hoxiFailure(@"region_capture_unavailable");
  }
  return @{
   @"image": [jpeg base64EncodedStringWithOptions:0],
   @"width": @(outW),
   @"height": @(outH),
  };
 }
 return hoxiFailure(@"region_capture_unavailable");
}
