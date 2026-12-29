//go:build darwin && cgo

#import "platform_darwin_internal.h"
#import <unistd.h>

NSDictionary *hoxiFailure(NSString *message) { return @{ @"error":message }; }
static NSDictionary *failure(NSString *message) { return hoxiFailure(message); }
NSString *hoxiSafeSubstrPrefix(NSString *s, NSUInteger limit) {
 if (s.length <= limit) return s;
 NSUInteger cut = limit;
 if (cut > 0) {
  unichar c = [s characterAtIndex:cut - 1];
  if (c >= 0xD800 && c <= 0xDBFF) cut--;
 }
 return [s substringToIndex:cut];
}
static NSString *safeSubstrPrefix(NSString *s, NSUInteger limit) { return hoxiSafeSubstrPrefix(s, limit); }
static NSString *safeSubstrSuffix(NSString *s, NSUInteger limit) {
 if (s.length <= limit) return s;
 NSUInteger start = s.length - limit;
 unichar c = [s characterAtIndex:start];
 if (c >= 0xDC00 && c <= 0xDFFF && start + 1 < s.length) start++;
 return [s substringFromIndex:start];
}
NSString *hoxiShortText(id value, NSUInteger limit) {
 NSString *s = [value isKindOfClass:NSString.class] ? value : @"";
 return hoxiSafeSubstrPrefix(s, limit);
}
static NSString *shortText(id value, NSUInteger limit) { return hoxiShortText(value, limit); }
NSString *hoxiShortValueText(id value, NSUInteger limit) {
 NSString *s = [value isKindOfClass:NSString.class] ? value : @"";
 if (s.length <= limit) return s;
 if (limit < 32) return hoxiSafeSubstrPrefix(s, limit);
 NSUInteger head = (limit - 7) / 2;
 NSUInteger tail = limit - 7 - head;
 return [NSString stringWithFormat:@"%@ [...] %@", hoxiSafeSubstrPrefix(s, head), safeSubstrSuffix(s, tail)];
}
static NSString *shortValueText(id value, NSUInteger limit) { return hoxiShortValueText(value, limit); }
static NSDictionary *rectJSON(CGRect r) {
 return @{ @"x":@(r.origin.x), @"y":@(r.origin.y), @"width":@(r.size.width), @"height":@(r.size.height) };
}
BOOL hoxiIsAXErrorValue(id v) {
 if (!v) return YES;
 CFTypeRef ref = (__bridge CFTypeRef)v;
 return CFGetTypeID(ref) == AXValueGetTypeID() && AXValueGetType((AXValueRef)ref) == kAXValueAXErrorType;
}
static BOOL isAXErrorValue(id v) { return hoxiIsAXErrorValue(v); }
id hoxiAXValue(AXUIElementRef el, CFStringRef name) {
 CFTypeRef value = NULL;
 if (AXUIElementCopyAttributeValue(el, name, &value) != kAXErrorSuccess) return nil;
 return CFBridgingRelease(value);
}
static id axValue(AXUIElementRef el, CFStringRef name) { return hoxiAXValue(el, name); }
CGRect hoxiAXRectFromValues(id pos, id size) {
 CGPoint p = CGPointZero;
 CGSize s = CGSizeZero;
 if (pos && !isAXErrorValue(pos) && CFGetTypeID((__bridge CFTypeRef)pos) == AXValueGetTypeID()) {
  AXValueGetValue((__bridge AXValueRef)pos, kAXValueCGPointType, &p);
 }
 if (size && !isAXErrorValue(size) && CFGetTypeID((__bridge CFTypeRef)size) == AXValueGetTypeID()) {
  AXValueGetValue((__bridge AXValueRef)size, kAXValueCGSizeType, &s);
 }
 return (CGRect){p, s};
}
static CGRect axRectFromValues(id pos, id size) { return hoxiAXRectFromValues(pos, size); }
CGRect hoxiAXRect(AXUIElementRef el) {
 return hoxiAXRectFromValues(axValue(el, kAXPositionAttribute), axValue(el, kAXSizeAttribute));
}
static CGRect axRect(AXUIElementRef el) { return hoxiAXRect(el); }
NSArray *hoxiAXBatchAttributes(void) {
 static NSArray *attrs = nil;
 static dispatch_once_t onceToken;
 dispatch_once(&onceToken, ^{
  attrs = @[
   (__bridge NSString *)kAXRoleAttribute,
   (__bridge NSString *)kAXSubroleAttribute,
   (__bridge NSString *)kAXTitleAttribute,
   (__bridge NSString *)kAXDescriptionAttribute,
   (__bridge NSString *)kAXHelpAttribute,
   @"AXPlaceholderValue",
   (__bridge NSString *)kAXValueAttribute,
   (__bridge NSString *)kAXPositionAttribute,
   (__bridge NSString *)kAXSizeAttribute,
   (__bridge NSString *)kAXFocusedAttribute,
   (__bridge NSString *)kAXEnabledAttribute,
   (__bridge NSString *)kAXChildrenAttribute,
   @"AXIdentifier",
   (__bridge NSString *)kAXSelectedAttribute,
   (__bridge NSString *)kAXExpandedAttribute
  ];
 });
 return attrs;
}
static NSArray *axBatchAttributes(void) { return hoxiAXBatchAttributes(); }
BOOL hoxiIsInteractiveRole(NSString *role, NSString *subrole) {
 static NSSet<NSString *> *roles = nil;
 static NSSet<NSString *> *subroles = nil;
 static dispatch_once_t onceToken;
 dispatch_once(&onceToken, ^{
  roles = [NSSet setWithArray:@[
   @"AXButton", @"AXTextField", @"AXTextArea", @"AXComboBox", @"AXSearchField",
   @"AXSecureTextField", @"AXCheckBox", @"AXRadioButton", @"AXPopUpButton",
   @"AXMenuButton", @"AXMenuItem", @"AXMenuBarItem", @"AXLink", @"AXTab", @"AXSwitch",
   @"AXSlider", @"AXIncrementor", @"AXDisclosureTriangle", @"AXSegmentedControl",
   @"AXColorWell", @"AXDateField", @"AXTimeField"
  ]];
  subroles = [NSSet setWithArray:@[
   @"AXSecureTextField", @"AXSearchField", @"AXSwitch", @"AXTabButton",
   @"AXCloseButton", @"AXMinimizeButton", @"AXZoomButton", @"AXFullScreenButton",
   @"AXToggle"
  ]];
 });
 return [roles containsObject:role] || [subroles containsObject:subrole];
}
static BOOL isInteractiveRole(NSString *role, NSString *subrole) { return hoxiIsInteractiveRole(role, subrole); }
static BOOL isContainerRole(NSString *role) {
 static NSSet<NSString *> *containers = nil;
 static dispatch_once_t onceToken;
 dispatch_once(&onceToken, ^{
  containers = [NSSet setWithArray:@[
   @"AXWindow", @"AXSheet", @"AXDialog", @"AXGroup", @"AXScrollArea",
   @"AXSplitGroup", @"AXLayoutArea", @"AXList", @"AXWebArea", @"AXGenericElement",
   @"AXOutline", @"AXTable", @"AXRow", @"AXColumn", @"AXCell", @"AXSection",
   @"AXToolbar", @"AXTabGroup", @"AXSplitter", @"AXGrowArea", @"AXMatte",
   @"AXRuler", @"AXPopover", @"AXDrawer", @"AXScrollBar", @"AXUnknown",
   @"AXApplication"
  ]];
 });
 return [containers containsObject:role];
}
static NSArray *axLabelAttributes(void) {
 static NSArray *attrs = nil;
 static dispatch_once_t onceToken;
 dispatch_once(&onceToken, ^{
  attrs = @[
   (__bridge NSString *)kAXRoleAttribute,
   (__bridge NSString *)kAXSubroleAttribute,
   (__bridge NSString *)kAXTitleAttribute,
   (__bridge NSString *)kAXDescriptionAttribute,
   (__bridge NSString *)kAXValueAttribute,
   (__bridge NSString *)kAXChildrenAttribute
  ];
 });
 return attrs;
}
NSString *hoxiExtractChildLabel(NSArray *children, int depth, int *budget) {
 if (depth > 2 || *budget <= 0 || ![children isKindOfClass:NSArray.class]) return @"";
 CFArrayRef labelAttrs = (__bridge CFArrayRef)axLabelAttributes();
 for (id child in children) {
  if (*budget <= 0) break;
  (*budget)--;
  AXUIElementRef ref = (__bridge AXUIElementRef)child;
  CFArrayRef rawVals = NULL;
  if (AXUIElementCopyMultipleAttributeValues(ref, labelAttrs, 0, &rawVals) != kAXErrorSuccess || !rawVals) continue;
  NSArray *vals = CFBridgingRelease(rawVals);
  if (vals.count < 6) continue;
  NSString *role = isAXErrorValue(vals[0]) ? @"" : shortText(vals[0], 80);
  NSString *subrole = isAXErrorValue(vals[1]) ? @"" : shortText(vals[1], 80);
  if ([role isEqualToString:@"AXSecureTextField"] || [subrole isEqualToString:@"AXSecureTextField"]) continue;
  NSString *label = isAXErrorValue(vals[2]) ? @"" : shortText(vals[2], 256);
  if (!label.length && !isAXErrorValue(vals[3])) label = shortText(vals[3], 256);
  if (!label.length && [role isEqualToString:@"AXStaticText"] && !isAXErrorValue(vals[4])) {
   label = shortText(vals[4], 256);
  }
  if (label.length) return label;
  if (!isAXErrorValue(vals[5]) && [vals[5] isKindOfClass:NSArray.class] && [(NSArray *)vals[5] count] > 0) {
   NSString *nested = hoxiExtractChildLabel(vals[5], depth + 1, budget);
   if (nested.length) return nested;
  }
 }
 return @"";
}
static NSString *extractChildLabel(NSArray *children, int depth, int *budget) { return hoxiExtractChildLabel(children, depth, budget); }
typedef struct {
 __unsafe_unretained NSMutableArray *visibleInteractive;
 __unsafe_unretained NSMutableArray *visibleContent;
 CGRect windowRect;
 int visited;
 int maxVisited;
 int actionChecks;
 CFAbsoluteTime deadline;
 BOOL complete;
} HoxiAXCollector;
BOOL hoxiNodeSupportsPress(AXUIElementRef node) {
 CFArrayRef raw = NULL;
 if (AXUIElementCopyActionNames(node, &raw) != kAXErrorSuccess || !raw) return NO;
 NSArray *actions = CFBridgingRelease(raw);
 return [actions containsObject:(__bridge NSString *)kAXPressAction];
}
static BOOL nodeSupportsPress(AXUIElementRef node) { return hoxiNodeSupportsPress(node); }
static void collectAX(AXUIElementRef node, HoxiAXCollector *ctx, int depth) {
 if (depth > 32 || ctx->visited >= ctx->maxVisited || CFAbsoluteTimeGetCurrent() >= ctx->deadline) {
  ctx->complete = NO;
  return;
 }
 ctx->visited++;
 CFArrayRef rawVals = NULL;
 if (AXUIElementCopyMultipleAttributeValues(node, (__bridge CFArrayRef)axBatchAttributes(), 0, &rawVals) != kAXErrorSuccess || !rawVals) {
  ctx->complete = NO;
  return;
 }
 NSArray *vals = CFBridgingRelease(rawVals);
 if (vals.count < 15 || isAXErrorValue(vals[0])) { ctx->complete = NO; return; }

 NSString *role = isAXErrorValue(vals[0]) ? @"" : shortText(vals[0], 80);
 if ([role isEqualToString:@"AXScrollBar"]) return;
 NSString *subrole = isAXErrorValue(vals[1]) ? @"" : shortText(vals[1], 80);
 BOOL secure = [subrole isEqualToString:@"AXSecureTextField"] || [role isEqualToString:@"AXSecureTextField"];
 BOOL interactive = secure || isInteractiveRole(role, subrole);
 NSString *name = @"";
 NSString *value = @"";
 NSNumber *checkedNum = nil;
 if (!secure) {
  if (!isAXErrorValue(vals[2])) name = shortText(vals[2], 256);
  if (!name.length && !isAXErrorValue(vals[3])) name = shortText(vals[3], 256);
  if (!name.length && !isAXErrorValue(vals[4])) name = shortText(vals[4], 256);
  if (!name.length && !isAXErrorValue(vals[5])) name = shortText(vals[5], 256);
  if (!isAXErrorValue(vals[6])) {
   value = shortValueText(vals[6], 1000);
   if ([vals[6] isKindOfClass:NSNumber.class] &&
       ([role isEqualToString:@"AXCheckBox"] || [role isEqualToString:@"AXSwitch"] ||
        [role isEqualToString:@"AXRadioButton"] || [subrole isEqualToString:@"AXSwitch"] ||
        [subrole isEqualToString:@"AXToggle"])) {
    checkedNum = @([(NSNumber *)vals[6] intValue] != 0);
   }
  }
 }
 CGRect r = axRectFromValues(vals[7], vals[8]);
 BOOL hasSize = (r.size.width > 0.5 && r.size.height > 0.5);
 BOOL visible = hasSize && (CGRectIsEmpty(ctx->windowRect) || CGRectIntersectsRect(r, ctx->windowRect));
 id children = isAXErrorValue(vals[11]) ? nil : vals[11];
 if (isAXErrorValue(vals[11])) {
  AXError childError = kAXErrorSuccess;
  AXValueGetValue((__bridge AXValueRef)vals[11], kAXValueAXErrorType, &childError);
  if (childError != kAXErrorAttributeUnsupported && childError != kAXErrorNoValue) ctx->complete = NO;
 }

 // Promote custom clickable containers (Electron/SwiftUI AXGroup/AXCell/AXImage/AXRow)
 // that expose AXPress even when they do not use a standard button role.
 if (!interactive && !secure && visible && ctx->actionChecks < 80 &&
     r.size.width > 12.0 && r.size.height > 12.0 &&
     (CGRectIsEmpty(ctx->windowRect) || r.size.width < ctx->windowRect.size.width * 0.85 || r.size.height < ctx->windowRect.size.height * 0.45) &&
     ([role isEqualToString:@"AXGroup"] || [role isEqualToString:@"AXCell"] || [role isEqualToString:@"AXRow"] ||
      [role isEqualToString:@"AXImage"] || [role isEqualToString:@"AXStaticText"] || [role isEqualToString:@"AXGenericElement"])) {
  if (name.length > 0 || (r.size.width <= 96.0 && r.size.height <= 96.0)) {
   ctx->actionChecks++;
   if (nodeSupportsPress(node)) {
    interactive = YES;
   }
  }
 }

 if (interactive && !secure && visible && !name.length && !value.length &&
     r.size.width > 12.0 && r.size.height > 12.0 &&
     [children isKindOfClass:NSArray.class] && [(NSArray *)children count] > 0) {
  int labelBudget = 8;
  name = extractChildLabel(children, 0, &labelBudget);
 }

 if (!secure && name.length > 0 && value.length > 0) {
  if ([name isEqualToString:value]) {
   value = @"";
  } else if ([role isEqualToString:@"AXStaticText"] &&
             ([value hasPrefix:name] || (name.length > 40 && [value hasPrefix:safeSubstrPrefix(name, 32)]))) {
   name = @"";
  }
 }

 BOOL isThinNamelessChrome = interactive && !secure && !name.length && !value.length && (r.size.width <= 12.0 || r.size.height <= 12.0);
 BOOL shouldEmit = secure || (interactive && visible && !isThinNamelessChrome) ||
  (!isContainerRole(role) && visible && (name.length > 0 || value.length > 0)) ||
  (visible && name.length > 0 && value.length > 0);
 if (shouldEmit) {
  NSMutableDictionary *entry = [@{
   @"role": role,
   @"name": name,
   @"value": value,
   @"secure": (secure ? @YES : @NO),
   @"bounds": rectJSON(r),
   @"depth": @(depth)
  } mutableCopy];
  if (!secure && !isAXErrorValue(vals[12])) {
   NSString *nativeID = shortText(vals[12], 256);
   if (nativeID.length) entry[@"nativeID"] = nativeID;
  }
  if (!isAXErrorValue(vals[9]) && [vals[9] isKindOfClass:NSNumber.class] && [vals[9] boolValue]) {
   entry[@"focused"] = @YES;
  }
  if (interactive && !isAXErrorValue(vals[10]) && [vals[10] isKindOfClass:NSNumber.class] && ![vals[10] boolValue]) {
   entry[@"disabled"] = @YES;
  }
  if (!secure && checkedNum != nil) entry[@"checked"] = checkedNum;
  if (!secure && !isAXErrorValue(vals[13]) && [vals[13] isKindOfClass:NSNumber.class]) {
   entry[@"selected"] = @([(NSNumber *)vals[13] boolValue]);
  }
  if (!secure && !isAXErrorValue(vals[14]) && [vals[14] isKindOfClass:NSNumber.class]) {
   entry[@"expanded"] = @([(NSNumber *)vals[14] boolValue]);
  }
  if (interactive) {
   [ctx->visibleInteractive addObject:entry];
  } else {
   if (ctx->visibleContent.count < 900) [ctx->visibleContent addObject:entry];
   else ctx->complete = NO;
  }
 }
 if (secure) return;
 BOOL isOverlayContainer = [role isEqualToString:@"AXSheet"] || [role isEqualToString:@"AXPopover"] ||
  [role isEqualToString:@"AXDialog"] || [role isEqualToString:@"AXMenu"];
 if (depth > 0 && !isOverlayContainer && !CGRectIsEmpty(ctx->windowRect)) {
  if (hasSize && !visible) return;
  if (!hasSize && ([role isEqualToString:@"AXRow"] || [role isEqualToString:@"AXCell"])) return;
 }
 id walkChildren = children;
 if ([children isKindOfClass:NSArray.class] && [(NSArray *)children count] > 20) {
  if ([role isEqualToString:@"AXOutline"] || [role isEqualToString:@"AXTable"]) {
   id visRows = axValue(node, kAXVisibleRowsAttribute);
   if ([visRows isKindOfClass:NSArray.class] && [(NSArray *)visRows count] > 0) {
    walkChildren = visRows;
   } else {
    id visChildren = axValue(node, kAXVisibleChildrenAttribute);
    if ([visChildren isKindOfClass:NSArray.class] && [(NSArray *)visChildren count] > 0) {
     walkChildren = visChildren;
    }
   }
  } else if ([role isEqualToString:@"AXList"]) {
   id visChildren = axValue(node, kAXVisibleChildrenAttribute);
   if ([visChildren isKindOfClass:NSArray.class] && [(NSArray *)visChildren count] > 0) {
    walkChildren = visChildren;
   }
  }
 }
 if ([walkChildren isKindOfClass:NSArray.class]) {
  CGRect savedRect = ctx->windowRect;
  if ([role isEqualToString:@"AXSheet"] && !CGRectIsEmpty(r)) {
   ctx->windowRect = CGRectIsEmpty(savedRect) ? r : CGRectUnion(savedRect, r);
  }
  for (id child in walkChildren) {
   if (ctx->visited >= ctx->maxVisited || CFAbsoluteTimeGetCurrent() >= ctx->deadline) { ctx->complete = NO; break; }
   collectAX((__bridge AXUIElementRef)child, ctx, depth + 1);
  }
  ctx->windowRect = savedRect;
 }
}
static NSMutableArray *mergeAXBuckets(NSMutableArray *visibleInteractive, NSMutableArray *visibleContent) {
 const NSUInteger maxElements = 300;
 NSMutableArray *merged = [NSMutableArray arrayWithCapacity:maxElements];
 if (visibleInteractive.count <= maxElements) {
  [merged addObjectsFromArray:visibleInteractive];
 } else {
  // Preserve focused controls plus evenly distributed samples across the whole tree
  // rather than dropping the entire middle band of the window.
  NSMutableIndexSet *picked = [NSMutableIndexSet indexSet];
  for (NSUInteger i = 0; i < visibleInteractive.count && picked.count < 32; i++) {
   if ([visibleInteractive[i][@"focused"] boolValue] || [visibleInteractive[i][@"secure"] boolValue]) {
    [picked addIndex:i];
   }
  }
  NSUInteger slots = maxElements - picked.count;
  double step = (double)visibleInteractive.count / (double)MAX((NSUInteger)1, slots);
  for (NSUInteger k = 0; k < slots; k++) {
   NSUInteger idx = MIN(visibleInteractive.count - 1, (NSUInteger)(k * step));
   while ([picked containsIndex:idx] && idx + 1 < visibleInteractive.count) idx++;
   [picked addIndex:idx];
  }
  [picked enumerateIndexesUsingBlock:^(NSUInteger idx, BOOL *stop) {
   (void)stop;
   [merged addObject:visibleInteractive[idx]];
  }];
 }
 if (merged.count < maxElements && visibleContent.count > 0) {
  NSUInteger remain = maxElements - merged.count;
  if (visibleContent.count <= remain) {
   [merged addObjectsFromArray:visibleContent];
  } else {
   [merged addObjectsFromArray:[visibleContent subarrayWithRange:NSMakeRange(visibleContent.count - remain, remain)]];
  }
 }
 for (NSUInteger i = 0; i < merged.count; i++) {
  merged[i][@"id"] = @(i + 1);
 }
 return merged;
}
NSArray *hoxiAppWindows(pid_t pid) {
 NSArray *all = CFBridgingRelease(CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID));
 NSMutableArray *normal = [NSMutableArray array];
 NSMutableArray *overlays = [NSMutableArray array];
 for (NSDictionary *row in all) {
  if ([row[(id)kCGWindowOwnerPID] intValue] != pid) continue;
  int layer = [row[(id)kCGWindowLayer] intValue];
  if (layer < 0 || layer > kCGPopUpMenuWindowLevel) continue;
  NSNumber *alphaNum = row[(id)kCGWindowAlpha];
  if (alphaNum != nil && alphaNum.doubleValue <= 0.01) continue;
  CGRect r;
  if (!CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)row[(id)kCGWindowBounds], &r)) continue;
  if (layer == 0) {
   if (r.size.width < 1 || r.size.height < 1) continue;
   [normal addObject:@{ @"id":[row[(id)kCGWindowNumber] stringValue], @"title":shortText(row[(id)kCGWindowName], 256), @"bounds":rectJSON(r) }];
  } else {
   if (r.size.width < 16 || r.size.height < 16) continue;
   [overlays addObject:@{ @"id":[row[(id)kCGWindowNumber] stringValue], @"title":shortText(row[(id)kCGWindowName], 256), @"bounds":rectJSON(r) }];
  }
  if (normal.count + overlays.count >= 64) break;
 }
 [normal addObjectsFromArray:overlays];
 return normal;
}
static NSArray *appWindows(pid_t pid) { return hoxiAppWindows(pid); }
static BOOL sameWindowRect(CGRect r, NSDictionary *bounds) {
 return !CGRectIsEmpty(r) && fabs(r.origin.x - [bounds[@"x"] doubleValue]) < 4 &&
        fabs(r.origin.y - [bounds[@"y"] doubleValue]) < 4 &&
        fabs(r.size.width - [bounds[@"width"] doubleValue]) < 4 &&
        fabs(r.size.height - [bounds[@"height"] doubleValue]) < 4;
}
// AX and WindowServer expose different IDs. Geometry may join the two only
// when it identifies exactly one window on both sides.
id hoxiSelectedAXWindow(AXUIElementRef root, NSArray *windows, NSDictionary *selected) {
 NSDictionary *bounds = selected[@"bounds"];
 for (NSDictionary *w in windows) {
  if ([w[@"id"] isEqualToString:selected[@"id"]]) continue;
  NSDictionary *b = w[@"bounds"];
  CGRect r = CGRectMake([b[@"x"] doubleValue], [b[@"y"] doubleValue], [b[@"width"] doubleValue], [b[@"height"] doubleValue]);
  if (sameWindowRect(r, bounds)) return nil;
 }
 NSArray *axWindows = axValue(root, kAXWindowsAttribute);
 if (![axWindows isKindOfClass:NSArray.class]) return nil;
 id result = nil;
 CFAbsoluteTime deadline = CFAbsoluteTimeGetCurrent() + 1.0;
 for (id w in axWindows) {
  if (CFAbsoluteTimeGetCurrent() >= deadline) return nil;
  if (!sameWindowRect(axRect((__bridge AXUIElementRef)w), bounds)) continue;
  if (result) return nil;
  result = w;
 }
 return result;
}
static id selectedAXWindow(AXUIElementRef root, NSArray *windows, NSDictionary *selected) { return hoxiSelectedAXWindow(root, windows, selected); }
static BOOL frontIs(pid_t pid) {
 return NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier == pid;
}
static BOOL isClickThroughDockCanvas(NSDictionary *row, CGPoint point) {
 if ([row[(id)kCGWindowLayer] intValue] != kCGDockWindowLevel) return NO;
 NSString *name = row[(id)kCGWindowName];
 if (![name isKindOfClass:NSString.class] || ![name isEqualToString:@"Dock"]) return NO;
 pid_t ownerPID = [row[(id)kCGWindowOwnerPID] intValue];
 NSRunningApplication *owner = [NSRunningApplication runningApplicationWithProcessIdentifier:ownerPID];
 if (![owner.bundleIdentifier isEqualToString:@"com.apple.dock"]) return NO;
 AXUIElementRef sys = AXUIElementCreateSystemWide();
 if (sys) {
  AXUIElementSetMessagingTimeout(sys, 0.1);
  AXUIElementRef hit = NULL;
  if (AXUIElementCopyElementAtPosition(sys, (float)point.x, (float)point.y, &hit) == kAXErrorSuccess && hit) {
   pid_t hitPID = 0;
   AXUIElementGetPid(hit, &hitPID);
   CFRelease(hit);
   CFRelease(sys);
   return hitPID != ownerPID;
  }
  CFRelease(sys);
 }
 return YES;
}
static BOOL pointOwned(CGPoint point, pid_t pid, NSString *windowID) {
 NSArray *all = CFBridgingRelease(CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID));
 for (NSDictionary *row in all) {
  int layer = [row[(id)kCGWindowLayer] intValue];
  if (layer < 0) continue;
  NSNumber *alphaNum = row[(id)kCGWindowAlpha];
  if (alphaNum != nil && alphaNum.doubleValue <= 0.01) continue;
  CGRect bounds;
  if (!CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)row[(id)kCGWindowBounds], &bounds)) continue;
  if (!CGRectContainsPoint(bounds, point)) continue;
  if (isClickThroughDockCanvas(row, point)) continue;
  pid_t rowPID = [row[(id)kCGWindowOwnerPID] intValue];
  if (rowPID == pid && [[row[(id)kCGWindowNumber] stringValue] isEqualToString:windowID]) {
   return YES;
  }
  return hoxiPointInAttachedPanel(point, rowPID, pid, windowID);
 }
 return NO;
}
CGEventFlags hoxiKeyFlags(NSDictionary *key) {
 CGEventFlags f = 0;
 if ([key[@"Control"] boolValue]) f |= kCGEventFlagMaskControl;
 if ([key[@"Alt"] boolValue]) f |= kCGEventFlagMaskAlternate;
 if ([key[@"Shift"] boolValue]) f |= kCGEventFlagMaskShift;
 if ([key[@"Meta"] boolValue]) f |= kCGEventFlagMaskCommand;
 return f;
}
static CGEventFlags flags(NSDictionary *key) { return hoxiKeyFlags(key); }
CGKeyCode hoxiKeyCode(NSString *key) {
 NSDictionary *codes = @{
  @"Enter":@36, @"Tab":@48, @"Space":@49, @"Backspace":@51, @"Escape":@53, @"Delete":@117,
  @"Home":@115, @"End":@119, @"PageUp":@116, @"PageDown":@121,
  @"ArrowLeft":@123, @"ArrowRight":@124, @"ArrowDown":@125, @"ArrowUp":@126,
  @"F1":@122, @"F2":@120, @"F3":@99, @"F4":@118, @"F5":@96, @"F6":@97,
  @"F7":@98, @"F8":@100, @"F9":@101, @"F10":@109, @"F11":@103, @"F12":@111,
  @"a":@0, @"s":@1, @"d":@2, @"f":@3, @"h":@4, @"g":@5, @"z":@6, @"x":@7,
  @"c":@8, @"v":@9, @"b":@11, @"q":@12, @"w":@13, @"e":@14, @"r":@15, @"y":@16,
  @"t":@17, @"1":@18, @"2":@19, @"3":@20, @"4":@21, @"6":@22, @"5":@23, @"=":@24,
  @"9":@25, @"7":@26, @"-":@27, @"8":@28, @"0":@29, @"]":@30, @"o":@31, @"u":@32,
  @"[":@33, @"i":@34, @"p":@35, @"l":@37, @"j":@38, @"'":@39, @"k":@40, @";":@41,
  @"\\":@42, @",":@43, @"/":@44, @"n":@45, @"m":@46, @".":@47, @"`":@50
 };
 NSNumber *code = codes[key] ?: codes[key.lowercaseString];
 return code ? (CGKeyCode)code.intValue : UINT16_MAX;
}
static CGKeyCode keyCode(NSString *key) { return hoxiKeyCode(key); }
static void postMouse(CGEventType type, CGPoint p, CGMouseButton button, int count, CGEventFlags modFlags) {
 CGEventRef e = CGEventCreateMouseEvent(NULL, type, p, button);
 if (e) {
  CGEventSetIntegerValueField(e, kCGEventSourceUserData, HOXI_COMPUTER_SYNTHETIC_EVENT_TAG);
  CGEventSetIntegerValueField(e, kCGMouseEventClickState, count);
  if (modFlags != 0) CGEventSetFlags(e, modFlags);
  CGEventPost(kCGHIDEventTap, e);
  CFRelease(e);
 }
}
void hoxiPostKeyToPid(pid_t pid, CGKeyCode code, CGEventFlags eventFlags) {
 CGEventRef down = CGEventCreateKeyboardEvent(NULL, code, true);
 CGEventRef up = CGEventCreateKeyboardEvent(NULL, code, false);
 CGEventSetIntegerValueField(down, kCGEventSourceUserData, HOXI_COMPUTER_SYNTHETIC_EVENT_TAG);
 CGEventSetIntegerValueField(up, kCGEventSourceUserData, HOXI_COMPUTER_SYNTHETIC_EVENT_TAG);
 CGEventSetFlags(down, eventFlags);
 CGEventSetFlags(up, 0);
 CGEventPostToPid(pid, down);
 CGEventPostToPid(pid, up);
 CFRelease(down);
 CFRelease(up);
}
static void postKeyToPid(pid_t pid, CGKeyCode code, CGEventFlags eventFlags) { hoxiPostKeyToPid(pid, code, eventFlags); }
static BOOL postUnicodeText(pid_t pid, NSString *raw) {
 NSString *normalized = [[raw stringByReplacingOccurrencesOfString:@"\r\n" withString:@"\n"] stringByReplacingOccurrencesOfString:@"\r" withString:@"\n"];
 NSArray<NSString *> *lines = [normalized componentsSeparatedByString:@"\n"];
 for (NSUInteger lineIdx = 0; lineIdx < lines.count; lineIdx++) {
  if (lineIdx > 0) {
   if (!frontIs(pid)) return NO;
   postKeyToPid(pid, 36, kCGEventFlagMaskShift);
   usleep(5000);
  }
  NSString *line = lines[lineIdx];
  NSUInteger i = 0;
  while (i < line.length) {
   if (!frontIs(pid)) return NO;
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
static NSDictionary *input(NSDictionary *payload) {
 pid_t pid = [payload[@"pid"] intValue];
 NSString *wanted = payload[@"windowID"];
 NSArray *windows = appWindows(pid);
 NSDictionary *window = nil;
 for (NSDictionary *w in windows) {
  if ([w[@"id"] isEqualToString:wanted]) { window = w; break; }
 }
 if (!window) return failure(@"window_closed");
 AXUIElementRef root = AXUIElementCreateApplication(pid);
 AXUIElementSetMessagingTimeout(root, 0.4);
 NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
 [app unhide];
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
 [app activateWithOptions:(NSApplicationActivateAllWindows | NSApplicationActivateIgnoringOtherApps)];
#pragma clang diagnostic pop
 AXUIElementSetAttributeValue(root, kAXFrontmostAttribute, kCFBooleanTrue);
 id axWindow = selectedAXWindow(root, windows, window);
 if (axWindow) {
  AXUIElementSetAttributeValue((__bridge AXUIElementRef)axWindow, kAXMainAttribute, kCFBooleanTrue);
  AXUIElementPerformAction((__bridge AXUIElementRef)axWindow, kAXRaiseAction);
 }
 for (int i = 0; i < 50 && !frontIs(pid); i++) usleep(10000);
 if (!frontIs(pid)) { CFRelease(root); return failure(@"target_app_not_frontmost"); }
 window = nil;
 for (NSDictionary *w in appWindows(pid)) {
  if ([w[@"id"] isEqualToString:wanted]) { window = w; break; }
 }
 NSDictionary *action = payload[@"action"], *bounds = window[@"bounds"], *expected = payload[@"expectedBounds"];
 if (!window || fabs([bounds[@"width"] doubleValue] - [expected[@"width"] doubleValue]) > 0.5 ||
     fabs([bounds[@"height"] doubleValue] - [expected[@"height"] doubleValue]) > 0.5) {
  CFRelease(root);
  return failure(@"window_resized_or_closed");
 }
 NSString *op = action[@"action"];
 if ([op isEqualToString:@"focus"] || [op isEqualToString:@"type"] || [op isEqualToString:@"key"]) {
  id focusedWindow = axValue(root, kAXFocusedWindowAttribute);
  if (!axWindow || !focusedWindow || !CFEqual((__bridge CFTypeRef)focusedWindow, (__bridge CFTypeRef)axWindow)) {
   CFRelease(root);
   return failure(@"target_window_not_focused");
  }
  if ([op isEqualToString:@"focus"]) { CFRelease(root); return @{}; }
  id focused = axValue(root, kAXFocusedUIElementAttribute);
  if (focused) {
   NSString *subrole = shortText(axValue((__bridge AXUIElementRef)focused, kAXSubroleAttribute), 80);
   NSString *role = shortText(axValue((__bridge AXUIElementRef)focused, kAXRoleAttribute), 80);
   if ([subrole isEqualToString:@"AXSecureTextField"] || [role isEqualToString:@"AXSecureTextField"]) {
    CFRelease(root);
    return failure(@"secure_field_requires_manual_input");
   }
  }
  if ([op isEqualToString:@"type"]) {
   if (!postUnicodeText(pid, action[@"text"] ?: @"")) {
    CFRelease(root);
    return failure(@"target_app_changed");
   }
  } else {
   NSDictionary *key = payload[@"key"];
   CGKeyCode code = keyCode(key[@"Key"]);
   if (code == UINT16_MAX) { CFRelease(root); return failure(@"unsupported_key"); }
   postKeyToPid(pid, code, flags(key));
  }
  CFRelease(root);
  return @{};
 }
 CFRelease(root);
 CGPoint start = CGPointMake([bounds[@"x"] doubleValue] + [action[@"x"] doubleValue], [bounds[@"y"] doubleValue] + [action[@"y"] doubleValue]);
 if (!pointOwned(start, pid, wanted)) return failure(@"target_window_occluded");
 if ([op isEqualToString:@"move"]) { postMouse(kCGEventMouseMoved, start, kCGMouseButtonLeft, 0, 0); return @{}; }
 if ([op isEqualToString:@"scroll"]) {
  CGEventRef event = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, -[action[@"deltaY"] intValue], -[action[@"deltaX"] intValue]);
  CGEventSetIntegerValueField(event, kCGEventSourceUserData, HOXI_COMPUTER_SYNTHETIC_EVENT_TAG);
  CGEventSetLocation(event, start);
  CGEventPost(kCGHIDEventTap, event);
  CFRelease(event);
  return @{};
 }
 NSString *button = action[@"button"];
 CGMouseButton b = [button isEqualToString:@"right"] ? kCGMouseButtonRight : [button isEqualToString:@"middle"] ? kCGMouseButtonCenter : kCGMouseButtonLeft;
 CGEventType down = b == kCGMouseButtonRight ? kCGEventRightMouseDown : b == kCGMouseButtonCenter ? kCGEventOtherMouseDown : kCGEventLeftMouseDown;
 CGEventType up = b == kCGMouseButtonRight ? kCGEventRightMouseUp : b == kCGMouseButtonCenter ? kCGEventOtherMouseUp : kCGEventLeftMouseUp;
 CGEventFlags modFlags = hoxiModifiersFlags(action[@"modifiers"]);
 if ([op isEqualToString:@"drag"]) {
  CGPoint end = CGPointMake([bounds[@"x"] doubleValue] + [action[@"endX"] doubleValue], [bounds[@"y"] doubleValue] + [action[@"endY"] doubleValue]);
  CGPoint current = start;
  postMouse(down, start, b, 1, 0);
  for (int i = 1; i <= 20; i++) {
   CGPoint next = CGPointMake(start.x + (end.x - start.x) * i / 20, start.y + (end.y - start.y) * i / 20);
   if (!frontIs(pid) || !pointOwned(next, pid, wanted)) { postMouse(up, current, b, 1, 0); return failure(@"target_app_changed"); }
   current = next;
   postMouse(kCGEventLeftMouseDragged, current, b, 1, 0);
   usleep(10000);
  }
  postMouse(up, current, b, 1, 0);
 } else {
  int count = MAX(1, [action[@"clickCount"] intValue]);
  for (int i = 1; i <= count; i++) {
   if (!frontIs(pid) || !pointOwned(start, pid, wanted)) return failure(@"target_app_changed");
   postMouse(down, start, b, i, modFlags);
   postMouse(up, start, b, i, modFlags);
   usleep(20000);
  }
 }
 return @{};
}
static void collectWindowAndSheets(id axWindow, pid_t pid, HoxiAXCollector *collector) {
 AXUIElementRef winRef = (__bridge AXUIElementRef)axWindow;
 CGRect winRect = axRect(winRef);
 collector->windowRect = winRect;
 collectAX(winRef, collector, 0);
 for (id sheet in hoxiAttachedSheetsForWindow(winRef, pid)) {
  if (collector->visited >= collector->maxVisited || CFAbsoluteTimeGetCurrent() >= collector->deadline) break;
  AXUIElementRef sheetRef = (__bridge AXUIElementRef)sheet;
  CGRect sheetRect = axRect(sheetRef);
  if (!CGRectIsEmpty(sheetRect)) {
   collector->windowRect = CGRectIsEmpty(winRect) ? sheetRect : CGRectUnion(winRect, sheetRect);
  }
  collectAX(sheetRef, collector, 1);
  collector->windowRect = winRect;
 }
}
static NSDictionary *inspect(NSDictionary *request) {
 pid_t pid = [request[@"pid"] intValue];
 NSArray *windows = appWindows(pid);
 NSString *wanted = request[@"windowID"];
 NSDictionary *selected = nil;
 for (NSDictionary *w in windows) {
  if (!wanted.length || [w[@"id"] isEqualToString:wanted]) { selected = w; break; }
 }
 if (!selected) return failure(@"no_visible_target_window");
 AXUIElementRef root = AXUIElementCreateApplication(pid);
 AXUIElementSetMessagingTimeout(root, 0.25);
 // Unlock Electron / Chromium / WebView accessibility trees on macOS; only wait
 // briefly when the target app actually accepts AXManualAccessibility.
 if (AXUIElementSetAttributeValue(root, CFSTR("AXManualAccessibility"), kCFBooleanTrue) == kAXErrorSuccess) {
  usleep(40000);
 }
 NSMutableArray *visibleInteractive = [NSMutableArray array];
 NSMutableArray *visibleContent = [NSMutableArray array];
 HoxiAXCollector collector = {
  .visibleInteractive = visibleInteractive,
  .visibleContent = visibleContent,
  .windowRect = CGRectZero,
  .visited = 0,
  .maxVisited = 4000,
  .deadline = CFAbsoluteTimeGetCurrent() + 1.5,
  .complete = YES
 };
 id axWindow = selectedAXWindow(root, windows, selected);
 if (axWindow) {
  collectWindowAndSheets(axWindow, pid, &collector);
  if (visibleInteractive.count < 4 && CFAbsoluteTimeGetCurrent() < collector.deadline - 0.15 && hoxiEnableEnhancedAX(root)) {
   id retryWindow = selectedAXWindow(root, windows, selected) ?: axWindow;
   NSMutableArray *retryInteractive = [NSMutableArray array];
   NSMutableArray *retryContent = [NSMutableArray array];
   HoxiAXCollector retry = {
    .visibleInteractive = retryInteractive, .visibleContent = retryContent,
    .windowRect = CGRectZero, .visited = 0, .maxVisited = 4000,
    .deadline = collector.deadline, .complete = YES
   };
   collectWindowAndSheets(retryWindow, pid, &retry);
   if (retryInteractive.count > visibleInteractive.count ||
       (retryInteractive.count == visibleInteractive.count && retryContent.count > visibleContent.count)) {
    visibleInteractive = retryInteractive;
    visibleContent = retryContent;
    collector = retry;
   }
  }
 }
 CFRelease(root);
 NSMutableArray *elements = mergeAXBuckets(visibleInteractive, visibleContent);
 BOOL complete = axWindow != nil && collector.complete && visibleInteractive.count + visibleContent.count <= 300;
 NSMutableDictionary *value = [@{ @"windows":windows, @"windowID":selected[@"id"], @"elements":elements,
                                  @"elementsComplete":@(complete), @"width":@0, @"height":@0 } mutableCopy];
 if ([request[@"image"] boolValue]) {
  if (!CGPreflightScreenCaptureAccess()) {
   CGRequestScreenCaptureAccess();
   return failure(@"screen_recording_permission_required");
  }
  double minCaptureEpochSec = [request[@"minCaptureMs"] doubleValue] / 1000.0;
  NSDictionary *cap = hoxiCaptureWindow((CGWindowID)[selected[@"id"] longLongValue], minCaptureEpochSec);
  if (cap[@"error"]) return cap;
  [value addEntriesFromDictionary:cap];
 }
 return value;
}
char *hoxi_computer_call(const char *operation, const char *payload) { @autoreleasepool {
 NSString *op = [NSString stringWithUTF8String:operation];
 NSData *data = [[NSString stringWithUTF8String:payload] dataUsingEncoding:NSUTF8StringEncoding];
 NSDictionary *request = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
 NSDictionary *result = nil;
 if ([op isEqualToString:@"permissions"]) result = hoxiPermissions(request);
 else if ([op isEqualToString:@"user_idle"]) result = hoxiUserIdle();
 else if ([op isEqualToString:@"cursor_pos"]) result = hoxiCursorPosition();
 else if ([op isEqualToString:@"release_capture_cache"]) {
  NSString *wid = [request[@"windowID"] isKindOfClass:NSString.class] ? request[@"windowID"] : @"";
  hoxiReleaseCaptureCache((CGWindowID)[wid longLongValue]);
  result = @{};
 }
 else if ([op isEqualToString:@"app_badge"]) result = hoxiAppBadge(request);
 else if ([op isEqualToString:@"apps"]) {
  NSDictionary<NSString *, NSString *> *badges = hoxiDockBadges();
  NSMutableArray *apps = [NSMutableArray array];
  for (NSRunningApplication *app in NSWorkspace.sharedWorkspace.runningApplications) {
   if (app.activationPolicy != NSApplicationActivationPolicyRegular || app.terminated || !app.launchDate || !app.executableURL || app.processIdentifier == getpid()) continue;
   NSString *started = [NSString stringWithFormat:@"%.6f", app.launchDate.timeIntervalSince1970];
   NSMutableDictionary *row = [@{ @"id":[NSString stringWithFormat:@"%d:%@", app.processIdentifier, started], @"pid":@(app.processIdentifier), @"name":app.localizedName ?: @"", @"bundleID":app.bundleIdentifier ?: @"", @"path":app.executableURL.path ?: @"", @"started":started } mutableCopy];
   NSString *badge = hoxiLookupDockBadge(badges, app.bundleURL.path, app.executableURL.path, app.localizedName);
   if (badge.length) row[@"badge"] = badge;
   [apps addObject:row];
  }
  result = @{ @"apps":apps };
 }
 else if (!AXIsProcessTrusted()) {
  AXIsProcessTrustedWithOptions((__bridge CFDictionaryRef)@{ (__bridge NSString *)kAXTrustedCheckOptionPrompt:@YES });
  result = failure(@"accessibility_permission_required");
 }
 else if ([op isEqualToString:@"inspect"]) result = inspect(request);
 else if ([op isEqualToString:@"input"]) result = input(request);
 else if ([op isEqualToString:@"semantic_input"]) result = hoxiSemanticInput(request);
 else if ([op isEqualToString:@"background_input"]) result = hoxiBackgroundInput(request);
 else if ([op isEqualToString:@"ocr"]) result = hoxiOCRRecognize(request);
 else if ([op isEqualToString:@"capture_region"]) result = hoxiCaptureWindowRegion(request);
 else if ([op isEqualToString:@"menu_list"]) result = hoxiListMenus(request);
 else if ([op isEqualToString:@"menu_trigger"]) result = hoxiTriggerMenu(request);
 else result = failure(@"unsupported_computer_operation");
 NSData *json = [NSJSONSerialization dataWithJSONObject:result ?: failure(@"native_computer_failure") options:0 error:nil];
 return strdup([[NSString alloc] initWithData:json encoding:NSUTF8StringEncoding].UTF8String);
}}
