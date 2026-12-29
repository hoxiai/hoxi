//go:build darwin && cgo

#import "platform_darwin_internal.h"
#import <unistd.h>

NSString *hoxiNormalizeAppBundlePath(id raw) {
 NSString *path = nil;
 if ([raw isKindOfClass:NSURL.class]) {
  path = [(NSURL *)raw path];
 } else if ([raw isKindOfClass:NSString.class]) {
  NSString *s = [(NSString *)raw stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
  if ([s hasPrefix:@"file://"]) {
   NSURL *u = [NSURL URLWithString:s];
   path = u.path ?: s;
  } else {
   path = s;
  }
 }
 if (!path.length) return @"";
 path = [path stringByStandardizingPath];
 while (path.length > 1 && [path hasSuffix:@"/"]) {
  path = [path substringToIndex:path.length - 1];
 }
 NSString *lower = path.lowercaseString;
 NSRange contentsRange = [lower rangeOfString:@".app/contents/"];
 if (contentsRange.location != NSNotFound) {
  lower = [lower substringToIndex:contentsRange.location + 4];
 }
 return lower;
}

NSString *hoxiSanitizeBadgeText(id raw) {
 NSString *s = nil;
 if ([raw isKindOfClass:NSString.class]) {
  s = (NSString *)raw;
 } else if ([raw isKindOfClass:NSNumber.class]) {
  s = [(NSNumber *)raw stringValue];
 }
 if (!s.length) return @"";
 s = [s stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
 if (!s.length) return @"";
 return hoxiSafeSubstrPrefix(s, 32);
}

static NSArray *hoxiDockBadgeAttributes(void) {
 static NSArray *attrs = nil;
 static dispatch_once_t onceToken;
 dispatch_once(&onceToken, ^{
  attrs = @[
   (__bridge NSString *)kAXSubroleAttribute,
   @"AXStatusLabel",
   (__bridge NSString *)kAXURLAttribute,
   (__bridge NSString *)kAXTitleAttribute
  ];
 });
 return attrs;
}

// Reads live unread Dock badges (AXStatusLabel) for running apps without ever
// triggering an Accessibility permission prompt or inspecting window content.
NSDictionary<NSString *, NSString *> *hoxiDockBadges(void) {
 if (!AXIsProcessTrusted()) return @{};
 NSArray<NSRunningApplication *> *docks = [NSRunningApplication runningApplicationsWithBundleIdentifier:@"com.apple.dock"];
 NSRunningApplication *dockApp = docks.firstObject;
 if (!dockApp || dockApp.terminated) return @{};

 AXUIElementRef dockRoot = AXUIElementCreateApplication(dockApp.processIdentifier);
 if (!dockRoot) return @{};
 AXUIElementSetMessagingTimeout(dockRoot, 0.15);

 NSMutableDictionary<NSString *, NSString *> *badges = [NSMutableDictionary dictionary];
 CFAbsoluteTime deadline = CFAbsoluteTimeGetCurrent() + 0.25;
 id rootChildren = hoxiAXValue(dockRoot, kAXChildrenAttribute);
 CFRelease(dockRoot);
 if (![rootChildren isKindOfClass:NSArray.class]) return badges;

 CFArrayRef batchAttrs = (__bridge CFArrayRef)hoxiDockBadgeAttributes();
 int inspected = 0;
 for (id listObj in (NSArray *)rootChildren) {
  if (inspected >= 256 || CFAbsoluteTimeGetCurrent() >= deadline) break;
  AXUIElementRef listRef = (__bridge AXUIElementRef)listObj;
  NSString *role = hoxiShortText(hoxiAXValue(listRef, kAXRoleAttribute), 40);
  if (![role isEqualToString:@"AXList"]) continue;
  id items = hoxiAXValue(listRef, kAXChildrenAttribute);
  if (![items isKindOfClass:NSArray.class]) continue;
  for (id itemObj in (NSArray *)items) {
   if (inspected >= 256 || CFAbsoluteTimeGetCurrent() >= deadline) break;
   inspected++;
   CFArrayRef rawVals = NULL;
   if (AXUIElementCopyMultipleAttributeValues((__bridge AXUIElementRef)itemObj, batchAttrs, 0, &rawVals) != kAXErrorSuccess || !rawVals) {
    continue;
   }
   NSArray *vals = CFBridgingRelease(rawVals);
   if (vals.count < 4) continue;
   NSString *subrole = hoxiIsAXErrorValue(vals[0]) ? @"" : hoxiShortText(vals[0], 64);
   if (![subrole isEqualToString:@"AXApplicationDockItem"]) continue;
   NSString *badge = hoxiIsAXErrorValue(vals[1]) ? @"" : hoxiSanitizeBadgeText(vals[1]);
   if (!badge.length) continue;
   if (!hoxiIsAXErrorValue(vals[2])) {
    NSString *normPath = hoxiNormalizeAppBundlePath(vals[2]);
    if (normPath.length) {
     badges[[@"path:" stringByAppendingString:normPath]] = badge;
    }
   }
   if (!hoxiIsAXErrorValue(vals[3])) {
    NSString *title = [hoxiShortText(vals[3], 128) stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet].lowercaseString;
    if (title.length) {
     NSString *titleKey = [@"title:" stringByAppendingString:title];
     if (!badges[titleKey]) badges[titleKey] = badge;
    }
   }
  }
 }
 return badges;
}

NSString *hoxiLookupDockBadge(NSDictionary<NSString *, NSString *> *badges, NSString *bundlePath, NSString *execPath, NSString *name) {
 if (!badges.count) return @"";
 NSString *normBundle = hoxiNormalizeAppBundlePath(bundlePath);
 if (normBundle.length) {
  NSString *hit = badges[[@"path:" stringByAppendingString:normBundle]];
  if (hit.length) return hit;
 }
 NSString *normExec = hoxiNormalizeAppBundlePath(execPath);
 if (normExec.length) {
  NSString *hit = badges[[@"path:" stringByAppendingString:normExec]];
  if (hit.length) return hit;
 }
 if ([name isKindOfClass:NSString.class]) {
  NSString *normTitle = [name stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet].lowercaseString;
  if (normTitle.length) {
   NSString *hit = badges[[@"title:" stringByAppendingString:normTitle]];
   if (hit.length) return hit;
  }
 }
 return @"";
}

NSDictionary *hoxiAppBadge(NSDictionary *payload) {
 NSString *bundlePath = [payload[@"bundlePath"] isKindOfClass:NSString.class] ? payload[@"bundlePath"] : @"";
 NSString *execPath = [payload[@"path"] isKindOfClass:NSString.class] ? payload[@"path"] : @"";
 NSString *name = [payload[@"name"] isKindOfClass:NSString.class] ? payload[@"name"] : @"";
 NSDictionary<NSString *, NSString *> *badges = hoxiDockBadges();
 NSString *badge = hoxiLookupDockBadge(badges, bundlePath, execPath, name);
 return @{ @"badge": badge ?: @"" };
}

// Conditional fallback for sparse Qt / Chromium accessibility trees (e.g.
// cross-platform desktop apps that ignore AXManualAccessibility). Only sets
// AXEnhancedUserInterface when not already enabled.
BOOL hoxiEnableEnhancedAX(AXUIElementRef root) {
 if (!root) return NO;
 id cur = hoxiAXValue(root, CFSTR("AXEnhancedUserInterface"));
 if ([cur isKindOfClass:NSNumber.class] && [cur boolValue]) {
  return NO;
 }
 if (AXUIElementSetAttributeValue(root, CFSTR("AXEnhancedUserInterface"), kCFBooleanTrue) == kAXErrorSuccess) {
  usleep(40000);
  return YES;
 }
 return NO;
}
