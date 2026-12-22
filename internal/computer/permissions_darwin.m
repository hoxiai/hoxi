//go:build darwin && cgo

#import "platform_darwin_internal.h"

static void openPrivacyPane(NSString *anchor) {
 NSString *url = [NSString stringWithFormat:@"x-apple.systempreferences:com.apple.preference.security?%@", anchor];
 [NSWorkspace.sharedWorkspace openURL:[NSURL URLWithString:url]];
}

static void resetTCC(NSString *service, NSString *bundleID) {
 if (!bundleID.length) return;
 NSTask *task = [NSTask new];
 task.executableURL = [NSURL fileURLWithPath:@"/usr/bin/tccutil"];
 task.arguments = @[@"reset", service, bundleID];
 task.standardOutput = [NSPipe pipe];
 task.standardError = [NSPipe pipe];
 NSError *err = nil;
 if ([task launchAndReturnError:&err]) [task waitUntilExit];
}

NSDictionary *hoxiPermissions(NSDictionary *request) {
 NSBundle *bundle = NSBundle.mainBundle;
 NSString *bundleID = bundle.bundleIdentifier ?: @"";
 NSString *appPath = bundle.bundlePath ?: @"";
 NSString *appName = [bundle objectForInfoDictionaryKey:@"CFBundleDisplayName"] ?: [bundle objectForInfoDictionaryKey:@"CFBundleName"] ?: [NSProcessInfo.processInfo processName] ?: @"Hoxi";
 NSString *prompt = [request[@"prompt"] isKindOfClass:NSString.class] ? request[@"prompt"] : @"";
 if ([prompt isEqualToString:@"screen"]) {
  CGRequestScreenCaptureAccess();
  if (!CGPreflightScreenCaptureAccess()) openPrivacyPane(@"Privacy_ScreenCapture");
 } else if ([prompt isEqualToString:@"accessibility"]) {
  AXIsProcessTrustedWithOptions((__bridge CFDictionaryRef)@{ (__bridge NSString *)kAXTrustedCheckOptionPrompt:@YES });
  if (!AXIsProcessTrusted()) openPrivacyPane(@"Privacy_Accessibility");
 } else if ([prompt isEqualToString:@"reset"]) {
  BOOL needAX = !AXIsProcessTrusted(), needScreen = !CGPreflightScreenCaptureAccess(), bothReady = !needAX && !needScreen;
  if (needAX || bothReady) {
   resetTCC(@"Accessibility", bundleID);
   AXIsProcessTrustedWithOptions((__bridge CFDictionaryRef)@{ (__bridge NSString *)kAXTrustedCheckOptionPrompt:@YES });
  }
  if (needScreen || bothReady) {
   resetTCC(@"ScreenCapture", bundleID);
   CGRequestScreenCaptureAccess();
  }
  if (!AXIsProcessTrusted()) openPrivacyPane(@"Privacy_Accessibility");
  else if (!CGPreflightScreenCaptureAccess()) openPrivacyPane(@"Privacy_ScreenCapture");
 } else if ([prompt isEqualToString:@"reveal"]) {
  NSURL *targetURL = bundle.bundleURL ?: bundle.executableURL;
  if (targetURL) [NSWorkspace.sharedWorkspace activateFileViewerSelectingURLs:@[targetURL]];
 }
 return @{
  @"supported":@YES, @"platform":@"darwin",
  @"accessibility":(AXIsProcessTrusted() ? @YES : @NO),
  @"screenRecording":(CGPreflightScreenCaptureAccess() ? @YES : @NO),
  @"foregroundOnly":@NO, @"semanticSupported":@YES, @"backgroundInput":@YES,
  @"appName":appName, @"bundleID":bundleID, @"appPath":appPath
 };
}
