//go:build darwin && cgo

#import "platform_darwin_internal.h"

// Strict allowlist of macOS per-app XPC panel services that AppKit attaches as
// modal sheets (NSOpenPanel / NSSavePanel / Print sheet) to a granted window.
// SecurityAgent, System Settings, Keychain, and other user apps are never allowed.
BOOL hoxiIsAllowedPanelBundleID(NSString *bundleID) {
 if (![bundleID isKindOfClass:NSString.class] || !bundleID.length) return NO;
 NSString *lower = bundleID.lowercaseString;
 return [lower isEqualToString:@"com.apple.appkit.xpc.openandsavepanelservice"] ||
        [lower isEqualToString:@"com.apple.print.pmprinterproxy"];
}

BOOL hoxiIsAllowedPanelPID(pid_t candidatePID, pid_t ownerPID) {
 if (candidatePID <= 0 || ownerPID <= 0) return NO;
 if (candidatePID == ownerPID) return YES;
 NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:candidatePID];
 if (!app || app.terminated) return NO;
 return hoxiIsAllowedPanelBundleID(app.bundleIdentifier);
}

// Returns all attached AXSheet elements owned by ownerPID or an allowlisted XPC
// Open/Save/Print panel service directly mounted onto axWindow.
NSArray *hoxiAllAttachedSheetsForWindow(AXUIElementRef axWindow, pid_t ownerPID) {
 if (!axWindow || ownerPID <= 0) return @[];
 NSMutableArray *result = [NSMutableArray array];
 id sheetsVal = hoxiAXValue(axWindow, CFSTR("AXSheets"));
 if ([sheetsVal isKindOfClass:NSArray.class]) {
  for (id item in (NSArray *)sheetsVal) {
   AXUIElementRef ref = (__bridge AXUIElementRef)item;
   pid_t sheetPID = 0;
   if (AXUIElementGetPid(ref, &sheetPID) == kAXErrorSuccess && hoxiIsAllowedPanelPID(sheetPID, ownerPID)) {
    [result addObject:item];
   }
  }
 }
 return result;
}

// Returns attached AXSheet elements owned by ownerPID or an allowlisted XPC
// Open/Save/Print panel service directly mounted onto axWindow, skipping any
// sheet already exposed in axWindow's direct AXChildren list.
NSArray *hoxiAttachedSheetsForWindow(AXUIElementRef axWindow, pid_t ownerPID) {
 if (!axWindow || ownerPID <= 0) return @[];
 id directChildren = hoxiAXValue(axWindow, kAXChildrenAttribute);
 NSArray *childrenArr = [directChildren isKindOfClass:NSArray.class] ? (NSArray *)directChildren : nil;
 NSMutableArray *result = [NSMutableArray array];
 for (id item in hoxiAllAttachedSheetsForWindow(axWindow, ownerPID)) {
  AXUIElementRef ref = (__bridge AXUIElementRef)item;
  BOOL alreadyChild = NO;
  for (id child in childrenArr) {
   if (CFEqual((__bridge CFTypeRef)child, ref)) {
    alreadyChild = YES;
    break;
   }
  }
  if (!alreadyChild) {
   [result addObject:item];
  }
 }
 return result;
}

// Verifies whether a window at point owned by candidatePID is an allowlisted
// Open/Save/Print panel sheet currently attached to ownerPID's target window.
BOOL hoxiPointInAttachedPanel(CGPoint point, pid_t candidatePID, pid_t ownerPID, NSString *windowID) {
 if (candidatePID == ownerPID || !hoxiIsAllowedPanelPID(candidatePID, ownerPID)) {
  return NO;
 }
 NSArray *windows = hoxiAppWindows(ownerPID);
 NSDictionary *selected = nil;
 for (NSDictionary *w in windows) {
  if ([w[@"id"] isEqualToString:windowID]) {
   selected = w;
   break;
  }
 }
 if (!selected) return NO;
 AXUIElementRef root = AXUIElementCreateApplication(ownerPID);
 AXUIElementSetMessagingTimeout(root, 0.2);
 id axWindow = hoxiSelectedAXWindow(root, windows, selected);
 CFRelease(root);
 if (!axWindow) return NO;
 NSArray *sheets = hoxiAllAttachedSheetsForWindow((__bridge AXUIElementRef)axWindow, ownerPID);
 for (id sheet in sheets) {
  AXUIElementRef ref = (__bridge AXUIElementRef)sheet;
  pid_t spid = 0;
  if (AXUIElementGetPid(ref, &spid) != kAXErrorSuccess || spid != candidatePID) continue;
  CGRect sr = hoxiAXRect(ref);
  if (!CGRectIsEmpty(sr) && CGRectContainsPoint(sr, point)) {
   return YES;
  }
 }
 return NO;
}
