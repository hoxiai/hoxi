//go:build darwin && cgo

#import "platform_darwin_internal.h"
#import <math.h>
#import <unistd.h>

CGEventFlags hoxiModifiersFlags(id modifiers) {
 if (![modifiers isKindOfClass:NSArray.class]) return 0;
 CGEventFlags f = 0;
 for (id raw in (NSArray *)modifiers) {
  if (![raw isKindOfClass:NSString.class]) continue;
  NSString *m = (NSString *)raw;
  if ([m isEqualToString:@"Control"]) f |= kCGEventFlagMaskControl;
  else if ([m isEqualToString:@"Alt"]) f |= kCGEventFlagMaskAlternate;
  else if ([m isEqualToString:@"Shift"]) f |= kCGEventFlagMaskShift;
  else if ([m isEqualToString:@"Meta"]) f |= kCGEventFlagMaskCommand;
 }
 return f;
}

static BOOL hoxiSameElementRect(CGRect a, NSDictionary *b) {
 if (![b isKindOfClass:NSDictionary.class]) return NO;
 return fabs(a.origin.x - [b[@"x"] doubleValue]) <= 3.0 &&
        fabs(a.origin.y - [b[@"y"] doubleValue]) <= 3.0 &&
        fabs(a.size.width - [b[@"width"] doubleValue]) <= 3.0 &&
        fabs(a.size.height - [b[@"height"] doubleValue]) <= 3.0;
}

typedef struct {
 __unsafe_unretained NSString *role;
 __unsafe_unretained NSString *name;
 __unsafe_unretained NSString *nativeID;
 __unsafe_unretained NSDictionary *bounds;
 CGRect windowRect;
 AXUIElementRef matched;
 int matches;
 int visited;
 int maxVisited;
 CFAbsoluteTime deadline;
 BOOL sawSecure;
 BOOL sawDisabled;
} HoxiAXFinder;

static void hoxiFindAXElement(AXUIElementRef node, HoxiAXFinder *ctx, int depth) {
 if (ctx->sawSecure || ctx->matches > 1 || depth > 32 || ctx->visited >= ctx->maxVisited || CFAbsoluteTimeGetCurrent() >= ctx->deadline) {
  return;
 }
 ctx->visited++;
 CFArrayRef rawVals = NULL;
 if (AXUIElementCopyMultipleAttributeValues(node, (__bridge CFArrayRef)hoxiAXBatchAttributes(), 0, &rawVals) != kAXErrorSuccess || !rawVals) {
  return;
 }
 NSArray *vals = CFBridgingRelease(rawVals);
 if (vals.count < 13 || hoxiIsAXErrorValue(vals[0])) return;

 NSString *role = hoxiShortText(vals[0], 80);
 if ([role isEqualToString:@"AXScrollBar"]) return;
 NSString *subrole = hoxiIsAXErrorValue(vals[1]) ? @"" : hoxiShortText(vals[1], 80);
 BOOL secure = [subrole isEqualToString:@"AXSecureTextField"] || [role isEqualToString:@"AXSecureTextField"];
 BOOL interactive = secure || hoxiIsInteractiveRole(role, subrole);

 NSString *name = @"";
 NSString *value = @"";
 if (!secure) {
  if (!hoxiIsAXErrorValue(vals[2])) name = hoxiShortText(vals[2], 256);
  if (!name.length && !hoxiIsAXErrorValue(vals[3])) name = hoxiShortText(vals[3], 256);
  if (!name.length && !hoxiIsAXErrorValue(vals[4])) name = hoxiShortText(vals[4], 256);
  if (!name.length && !hoxiIsAXErrorValue(vals[5])) name = hoxiShortText(vals[5], 256);
  if (!hoxiIsAXErrorValue(vals[6])) value = hoxiShortValueText(vals[6], 1000);
 }
 CGRect r = hoxiAXRectFromValues(vals[7], vals[8]);
 BOOL hasSize = (r.size.width > 0.5 && r.size.height > 0.5);
 BOOL visible = hasSize && (CGRectIsEmpty(ctx->windowRect) || CGRectIntersectsRect(r, ctx->windowRect));
 id children = hoxiIsAXErrorValue(vals[11]) ? nil : vals[11];

 if (!interactive && !secure && visible &&
     r.size.width > 12.0 && r.size.height > 12.0 &&
     [role isEqualToString:ctx->role] &&
     (CGRectIsEmpty(ctx->windowRect) || r.size.width < ctx->windowRect.size.width * 0.85 || r.size.height < ctx->windowRect.size.height * 0.45) &&
     ([role isEqualToString:@"AXGroup"] || [role isEqualToString:@"AXCell"] || [role isEqualToString:@"AXRow"] ||
      [role isEqualToString:@"AXImage"] || [role isEqualToString:@"AXStaticText"] || [role isEqualToString:@"AXGenericElement"])) {
  if (name.length > 0 || (r.size.width <= 96.0 && r.size.height <= 96.0)) {
   if (hoxiNodeSupportsPress(node)) {
    interactive = YES;
   }
  }
 }

 if (interactive && !secure && visible && !name.length && !value.length &&
     r.size.width > 12.0 && r.size.height > 12.0 &&
     [children isKindOfClass:NSArray.class] && [(NSArray *)children count] > 0) {
  int labelBudget = 8;
  name = hoxiExtractChildLabel(children, 0, &labelBudget);
 }
 if (!secure && name.length > 0 && value.length > 0) {
  if ([role isEqualToString:@"AXStaticText"] &&
      ([value hasPrefix:name] || (name.length > 40 && [value hasPrefix:hoxiSafeSubstrPrefix(name, 32)]))) {
   name = @"";
  }
 }
 NSString *nativeID = (!secure && !hoxiIsAXErrorValue(vals[12])) ? hoxiShortText(vals[12], 256) : @"";
 BOOL disabled = interactive && !hoxiIsAXErrorValue(vals[10]) && [vals[10] isKindOfClass:NSNumber.class] && ![vals[10] boolValue];

 if (hoxiSameElementRect(r, ctx->bounds)) {
  if (secure) {
   ctx->sawSecure = YES;
   return;
  }
  BOOL roleOK = [role isEqualToString:ctx->role];
  BOOL nameOK = [name isEqualToString:ctx->name];
  BOOL nativeOK = !ctx->nativeID.length || [nativeID isEqualToString:ctx->nativeID];
  if (roleOK && nameOK && nativeOK) {
   if (disabled) {
    ctx->sawDisabled = YES;
   } else {
    ctx->matches++;
    if (ctx->matches == 1) {
     ctx->matched = (AXUIElementRef)CFRetain(node);
    } else if (ctx->matched) {
     CFRelease(ctx->matched);
     ctx->matched = NULL;
    }
   }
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
   id visRows = hoxiAXValue(node, kAXVisibleRowsAttribute);
   if ([visRows isKindOfClass:NSArray.class] && [(NSArray *)visRows count] > 0) {
    walkChildren = visRows;
   } else {
    id visChildren = hoxiAXValue(node, kAXVisibleChildrenAttribute);
    if ([visChildren isKindOfClass:NSArray.class] && [(NSArray *)visChildren count] > 0) walkChildren = visChildren;
   }
  } else if ([role isEqualToString:@"AXList"]) {
   id visChildren = hoxiAXValue(node, kAXVisibleChildrenAttribute);
   if ([visChildren isKindOfClass:NSArray.class] && [(NSArray *)visChildren count] > 0) walkChildren = visChildren;
  }
 }
 if ([walkChildren isKindOfClass:NSArray.class]) {
  CGRect savedRect = ctx->windowRect;
  if ([role isEqualToString:@"AXSheet"] && !CGRectIsEmpty(r)) {
   ctx->windowRect = CGRectIsEmpty(savedRect) ? r : CGRectUnion(savedRect, r);
  }
  for (id child in walkChildren) {
   if (ctx->sawSecure || ctx->matches > 1 || ctx->visited >= ctx->maxVisited || CFAbsoluteTimeGetCurrent() >= ctx->deadline) break;
   hoxiFindAXElement((__bridge AXUIElementRef)child, ctx, depth + 1);
  }
  ctx->windowRect = savedRect;
 }
}

static BOOL hoxiElementHasAction(AXUIElementRef el, CFStringRef actionName) {
 CFArrayRef raw = NULL;
 if (AXUIElementCopyActionNames(el, &raw) != kAXErrorSuccess || !raw) return NO;
 NSArray *actions = CFBridgingRelease(raw);
 return [actions containsObject:(__bridge NSString *)actionName];
}

static BOOL hoxiIsTextInputRole(NSString *role) {
 return [role isEqualToString:@"AXTextField"] ||
        [role isEqualToString:@"AXTextArea"] ||
        [role isEqualToString:@"AXSearchField"] ||
        [role isEqualToString:@"AXComboBox"];
}

static NSDictionary *hoxiFindTargetWindow(pid_t pid, NSString *wanted, NSDictionary *expected, NSArray **outWindows) {
 NSArray *windows = hoxiAppWindows(pid);
 if (outWindows) *outWindows = windows;
 NSDictionary *window = nil;
 for (NSDictionary *w in windows) {
  if ([w[@"id"] isEqualToString:wanted]) { window = w; break; }
 }
 if (!window) return nil;
 NSDictionary *bounds = window[@"bounds"];
 if (expected && (fabs([bounds[@"width"] doubleValue] - [expected[@"width"] doubleValue]) > 0.5 ||
                  fabs([bounds[@"height"] doubleValue] - [expected[@"height"] doubleValue]) > 0.5)) {
  return nil;
 }
 return window;
}

static BOOL hoxiElementIsSecure(AXUIElementRef el) {
 if (!el) return NO;
 NSString *subrole = hoxiShortText(hoxiAXValue(el, kAXSubroleAttribute), 80);
 NSString *role = hoxiShortText(hoxiAXValue(el, kAXRoleAttribute), 80);
 return [subrole isEqualToString:@"AXSecureTextField"] || [role isEqualToString:@"AXSecureTextField"];
}

static BOOL hoxiFocusedElementIsSecure(AXUIElementRef root) {
 id focused = hoxiAXValue(root, kAXFocusedUIElementAttribute);
 if (!focused) return NO;
 return hoxiElementIsSecure((__bridge AXUIElementRef)focused);
}

static BOOL hoxiElementIsTextInput(AXUIElementRef el) {
 if (!el || hoxiElementIsSecure(el)) return NO;
 NSString *role = hoxiShortText(hoxiAXValue(el, kAXRoleAttribute), 80);
 if (hoxiIsTextInputRole(role)) return YES;
 if ([role isEqualToString:@"AXWebArea"] || [role isEqualToString:@"AXGroup"]) {
  Boolean settable = false;
  if (AXUIElementIsAttributeSettable(el, kAXSelectedTextAttribute, &settable) == kAXErrorSuccess && settable) {
   return YES;
  }
 }
 return NO;
}

static BOOL hoxiFocusedElementIsTextInput(AXUIElementRef root) {
 id focused = hoxiAXValue(root, kAXFocusedUIElementAttribute);
 if (!focused) return NO;
 return hoxiElementIsTextInput((__bridge AXUIElementRef)focused);
}

NSDictionary *hoxiSemanticInput(NSDictionary *payload) {
 pid_t pid = [payload[@"pid"] intValue];
 NSString *wanted = payload[@"windowID"];
 NSDictionary *expected = payload[@"expectedBounds"];
 NSDictionary *action = payload[@"action"];
 NSDictionary *element = payload[@"element"];
 if (![element isKindOfClass:NSDictionary.class]) return hoxiFailure(@"semantic_action_unsupported");

 NSArray *windows = nil;
 NSDictionary *window = hoxiFindTargetWindow(pid, wanted, expected, &windows);
 if (!window) return hoxiFailure(@"window_resized_or_closed");

 AXUIElementRef root = AXUIElementCreateApplication(pid);
 AXUIElementSetMessagingTimeout(root, 0.4);
 id axWindow = hoxiSelectedAXWindow(root, windows, window);
 if (!axWindow) {
  CFRelease(root);
  return hoxiFailure(@"semantic_action_unsupported");
 }
 CGRect winRect = hoxiAXRect((__bridge AXUIElementRef)axWindow);
 HoxiAXFinder finder = {
  .role = [element[@"role"] isKindOfClass:NSString.class] ? element[@"role"] : @"",
  .name = [element[@"name"] isKindOfClass:NSString.class] ? element[@"name"] : @"",
  .nativeID = [element[@"nativeID"] isKindOfClass:NSString.class] ? element[@"nativeID"] : @"",
  .bounds = element[@"bounds"],
  .windowRect = winRect,
  .matched = NULL,
  .matches = 0,
  .visited = 0,
  .maxVisited = 4000,
  .deadline = CFAbsoluteTimeGetCurrent() + 1.0,
  .sawSecure = NO,
  .sawDisabled = NO,
 };
 hoxiFindAXElement((__bridge AXUIElementRef)axWindow, &finder, 0);
 if (!finder.sawSecure && finder.matches == 0) {
  for (id sheet in hoxiAttachedSheetsForWindow((__bridge AXUIElementRef)axWindow, pid)) {
   if (finder.sawSecure || finder.matches > 1 || finder.visited >= finder.maxVisited || CFAbsoluteTimeGetCurrent() >= finder.deadline) break;
   AXUIElementRef sheetRef = (__bridge AXUIElementRef)sheet;
   CGRect sheetRect = hoxiAXRect(sheetRef);
   if (!CGRectIsEmpty(sheetRect)) {
    finder.windowRect = CGRectIsEmpty(winRect) ? sheetRect : CGRectUnion(winRect, sheetRect);
   }
   hoxiFindAXElement(sheetRef, &finder, 1);
   finder.windowRect = winRect;
  }
 }
 CFRelease(root);

 if (finder.sawSecure) {
  if (finder.matched) CFRelease(finder.matched);
  return hoxiFailure(@"secure_field_requires_manual_input");
 }
 if (finder.matches != 1 || !finder.matched) {
  if (finder.matched) CFRelease(finder.matched);
  if (finder.sawDisabled) return hoxiFailure(@"element_disabled");
  return hoxiFailure(@"semantic_action_unsupported");
 }

 AXUIElementRef targetEl = finder.matched;
 NSString *op = action[@"action"];
 NSDictionary *result = hoxiFailure(@"semantic_action_unsupported");

 if ([op isEqualToString:@"click"]) {
  CFStringRef chosen = NULL;
  if (hoxiElementHasAction(targetEl, kAXPressAction)) {
   chosen = kAXPressAction;
  } else if (([finder.role isEqualToString:@"AXPopUpButton"] || [finder.role isEqualToString:@"AXMenuButton"]) &&
             hoxiElementHasAction(targetEl, kAXShowMenuAction)) {
   chosen = kAXShowMenuAction;
  } else if (hoxiElementHasAction(targetEl, kAXPickAction)) {
   chosen = kAXPickAction;
  }
  if (chosen && AXUIElementPerformAction(targetEl, chosen) == kAXErrorSuccess) {
   result = @{};
  }
 } else if ([op isEqualToString:@"type"]) {
  NSString *role = hoxiShortText(hoxiAXValue(targetEl, kAXRoleAttribute), 80);
  NSString *subrole = hoxiShortText(hoxiAXValue(targetEl, kAXSubroleAttribute), 80);
  if ([role isEqualToString:@"AXSecureTextField"] || [subrole isEqualToString:@"AXSecureTextField"]) {
   CFRelease(targetEl);
   return hoxiFailure(@"secure_field_requires_manual_input");
  }
  NSString *trailingKey = [action[@"key"] isKindOfClass:NSString.class] ? action[@"key"] : @"";
  NSString *targetText = [action[@"text"] isKindOfClass:NSString.class] ? action[@"text"] : @"";
  Boolean settable = false;
  BOOL keyOK = !trailingKey.length || ([trailingKey isEqualToString:@"Enter"] && hoxiElementHasAction(targetEl, kAXConfirmAction));
  if (hoxiIsTextInputRole(role) && keyOK &&
      AXUIElementIsAttributeSettable(targetEl, kAXValueAttribute, &settable) == kAXErrorSuccess && settable) {
   id curRaw = hoxiAXValue(targetEl, kAXValueAttribute);
   BOOL curIsStringOrNil = (!curRaw || [curRaw isKindOfClass:NSString.class]);
   NSString *origVal = [curRaw isKindOfClass:NSString.class] ? curRaw : @"";
   if (curIsStringOrNil && ([action[@"clear"] boolValue] || origVal.length == 0)) {
    if (AXUIElementSetAttributeValue(targetEl, kAXValueAttribute, (__bridge CFStringRef)targetText) == kAXErrorSuccess) {
     id afterRaw = hoxiAXValue(targetEl, kAXValueAttribute);
     NSString *afterStr = [afterRaw isKindOfClass:NSString.class] ? afterRaw : nil;
     NSString *afterNorm = afterStr ?: @"";
     if ([afterNorm isEqualToString:targetText] && (afterStr != nil || targetText.length == 0)) {
      if ([trailingKey isEqualToString:@"Enter"]) {
       if (AXUIElementPerformAction(targetEl, kAXConfirmAction) == kAXErrorSuccess) {
        result = @{};
       } else {
        result = hoxiFailure(@"semantic_confirm_failed");
       }
      } else {
       result = @{};
      }
     } else if (![afterNorm isEqualToString:origVal]) {
      result = hoxiFailure(@"semantic_type_partial_mutation");
     }
    }
   }
  }
 }

 CFRelease(targetEl);
 return result;
}

static void hoxiTagBackgroundWindow(CGEventRef e, int64_t wid) {
 if (!e || wid <= 0) return;
 // CoreGraphics mouse window target fields route events to the specified
 // window inside pid without warping the global pointer or activating the app.
 CGEventSetIntegerValueField(e, (CGEventField)91, wid);
 CGEventSetIntegerValueField(e, (CGEventField)92, wid);
}

static BOOL hoxiWindowAlive(pid_t pid, NSString *wanted) {
 for (NSDictionary *w in hoxiAppWindows(pid)) {
  if ([w[@"id"] isEqualToString:wanted]) return YES;
 }
 return NO;
}

static BOOL hoxiPostUnicodeTextBackground(pid_t pid, NSString *wanted, NSString *raw) {
 NSString *normalized = [[raw stringByReplacingOccurrencesOfString:@"\r\n" withString:@"\n"] stringByReplacingOccurrencesOfString:@"\r" withString:@"\n"];
 NSArray<NSString *> *lines = [normalized componentsSeparatedByString:@"\n"];
 if (!hoxiWindowAlive(pid, wanted)) return NO;
 CFAbsoluteTime lastAliveCheck = CFAbsoluteTimeGetCurrent();
 for (NSUInteger lineIdx = 0; lineIdx < lines.count; lineIdx++) {
  if (lineIdx > 0) {
   CFAbsoluteTime now = CFAbsoluteTimeGetCurrent();
   if (now - lastAliveCheck >= 0.1) {
    if (!hoxiWindowAlive(pid, wanted)) return NO;
    lastAliveCheck = now;
   }
   hoxiPostKeyToPid(pid, 36, kCGEventFlagMaskShift);
   usleep(5000);
  }
  NSString *line = lines[lineIdx];
  NSUInteger i = 0;
  while (i < line.length) {
   CFAbsoluteTime now = CFAbsoluteTimeGetCurrent();
   if (now - lastAliveCheck >= 0.1) {
    if (!hoxiWindowAlive(pid, wanted)) return NO;
    lastAliveCheck = now;
   }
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

static BOOL hoxiPostBackgroundClick(pid_t pid, int64_t wid, NSString *wanted, CGPoint pt, CGMouseButton b, int count, CGEventFlags modFlags) {
 CGEventType downType = b == kCGMouseButtonRight ? kCGEventRightMouseDown : b == kCGMouseButtonCenter ? kCGEventOtherMouseDown : kCGEventLeftMouseDown;
 CGEventType upType = b == kCGMouseButtonRight ? kCGEventRightMouseUp : b == kCGMouseButtonCenter ? kCGEventOtherMouseUp : kCGEventLeftMouseUp;
 for (int i = 1; i <= count; i++) {
  if (!hoxiWindowAlive(pid, wanted)) return NO;
  CGEventRef down = CGEventCreateMouseEvent(NULL, downType, pt, b);
  CGEventRef up = CGEventCreateMouseEvent(NULL, upType, pt, b);
  if (down) {
   CGEventSetIntegerValueField(down, kCGEventSourceUserData, HOXI_COMPUTER_SYNTHETIC_EVENT_TAG);
   CGEventSetIntegerValueField(down, kCGMouseEventClickState, i);
   if (modFlags != 0) CGEventSetFlags(down, modFlags);
   hoxiTagBackgroundWindow(down, wid);
   CGEventPostToPid(pid, down);
   CFRelease(down);
  }
  if (up) {
   CGEventSetIntegerValueField(up, kCGEventSourceUserData, HOXI_COMPUTER_SYNTHETIC_EVENT_TAG);
   CGEventSetIntegerValueField(up, kCGMouseEventClickState, i);
   if (modFlags != 0) CGEventSetFlags(up, modFlags);
   hoxiTagBackgroundWindow(up, wid);
   CGEventPostToPid(pid, up);
   CFRelease(up);
  }
  usleep(20000);
 }
 return YES;
}

NSDictionary *hoxiBackgroundInput(NSDictionary *payload) {
 pid_t pid = [payload[@"pid"] intValue];
 NSString *wanted = payload[@"windowID"];
 NSDictionary *expected = payload[@"expectedBounds"];
 NSDictionary *action = payload[@"action"];
 NSString *op = action[@"action"];
 if ([op isEqualToString:@"focus"] || [op isEqualToString:@"drag"] || [op isEqualToString:@"move"]) {
  return hoxiFailure(@"background_input_unsupported");
 }
 NSArray *windows = nil;
 NSDictionary *window = hoxiFindTargetWindow(pid, wanted, expected, &windows);
 if (!window) return hoxiFailure(@"window_resized_or_closed");

 NSDictionary *bounds = window[@"bounds"];
 int64_t wid = [wanted longLongValue];

 if ([op isEqualToString:@"scroll"]) {
  CGPoint pt = CGPointMake([bounds[@"x"] doubleValue] + [action[@"x"] doubleValue], [bounds[@"y"] doubleValue] + [action[@"y"] doubleValue]);
  CGEventRef event = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, -[action[@"deltaY"] intValue], -[action[@"deltaX"] intValue]);
  if (!event) return hoxiFailure(@"background_input_unsupported");
  CGEventSetIntegerValueField(event, kCGEventSourceUserData, HOXI_COMPUTER_SYNTHETIC_EVENT_TAG);
  CGEventSetLocation(event, pt);
  hoxiTagBackgroundWindow(event, wid);
  CGEventPostToPid(pid, event);
  CFRelease(event);
  return @{};
 }

 if ([op isEqualToString:@"click"]) {
  CGPoint pt = CGPointMake([bounds[@"x"] doubleValue] + [action[@"x"] doubleValue], [bounds[@"y"] doubleValue] + [action[@"y"] doubleValue]);
  NSString *button = action[@"button"];
  CGMouseButton b = [button isEqualToString:@"right"] ? kCGMouseButtonRight : [button isEqualToString:@"middle"] ? kCGMouseButtonCenter : kCGMouseButtonLeft;
  int count = MAX(1, [action[@"clickCount"] intValue]);
  CGEventFlags modFlags = hoxiModifiersFlags(action[@"modifiers"]);
  if (!hoxiPostBackgroundClick(pid, wid, wanted, pt, b, count, modFlags)) {
   return hoxiFailure(@"window_resized_or_closed");
  }
  return @{};
 }

 if ([op isEqualToString:@"type"] || [op isEqualToString:@"key"]) {
  NSString *trailingKey = ([op isEqualToString:@"type"] && [action[@"key"] isKindOfClass:NSString.class]) ? action[@"key"] : @"";
  CGKeyCode trailingCode = UINT16_MAX;
  if ([op isEqualToString:@"key"] || trailingKey.length > 0) {
   NSDictionary *key = payload[@"key"];
   trailingCode = hoxiKeyCode(key[@"Key"]);
   if (trailingCode == UINT16_MAX) {
    return hoxiFailure(@"unsupported_key");
   }
  }
  AXUIElementRef root = AXUIElementCreateApplication(pid);
  AXUIElementSetMessagingTimeout(root, 0.4);
  id axWindow = hoxiSelectedAXWindow(root, windows, window);
  if (windows.count > 1) {
   id focusedWindow = hoxiAXValue(root, kAXFocusedWindowAttribute);
   if (!axWindow || !focusedWindow || !CFEqual((__bridge CFTypeRef)focusedWindow, (__bridge CFTypeRef)axWindow)) {
    CFRelease(root);
    return hoxiFailure(@"target_window_not_focused");
   }
  }
  NSDictionary *element = payload[@"element"];
  BOOL isOCRElement = [element isKindOfClass:NSDictionary.class] &&
                      [element[@"source"] isKindOfClass:NSString.class] &&
                      [(NSString *)element[@"source"] isEqualToString:@"ocr"];
  BOOL hasElementTarget = !isOCRElement && [op isEqualToString:@"type"] && [element isKindOfClass:NSDictionary.class] &&
                          [element[@"role"] isKindOfClass:NSString.class] && [(NSString *)element[@"role"] length] > 0;
  BOOL targetIsTextInput = NO;
  BOOL confirmedFocused = NO;
  BOOL didClick = NO;
  if (hasElementTarget) {
   if (!axWindow) {
    CFRelease(root);
    return hoxiFailure(@"background_input_unsupported");
   }
   HoxiAXFinder finder = {
    .role = element[@"role"] ?: @"",
    .name = [element[@"name"] isKindOfClass:NSString.class] ? element[@"name"] : @"",
    .nativeID = [element[@"nativeID"] isKindOfClass:NSString.class] ? element[@"nativeID"] : @"",
    .bounds = element[@"bounds"],
    .windowRect = hoxiAXRect((__bridge AXUIElementRef)axWindow),
    .matched = NULL,
    .matches = 0,
    .visited = 0,
    .maxVisited = 4000,
    .deadline = CFAbsoluteTimeGetCurrent() + 0.8,
    .sawSecure = NO,
    .sawDisabled = NO,
   };
   hoxiFindAXElement((__bridge AXUIElementRef)axWindow, &finder, 0);
   if (!finder.sawSecure && finder.matches == 0) {
    CGRect baseWinRect = finder.windowRect;
    for (id sheet in hoxiAttachedSheetsForWindow((__bridge AXUIElementRef)axWindow, pid)) {
     if (finder.sawSecure || finder.matches > 1 || finder.visited >= finder.maxVisited || CFAbsoluteTimeGetCurrent() >= finder.deadline) break;
     CGRect sr = hoxiAXRect((__bridge AXUIElementRef)sheet);
     finder.windowRect = CGRectIsEmpty(sr) ? baseWinRect : (CGRectIsEmpty(baseWinRect) ? sr : CGRectUnion(baseWinRect, sr));
     hoxiFindAXElement((__bridge AXUIElementRef)sheet, &finder, 1);
    }
    finder.windowRect = baseWinRect;
   }
   if (finder.sawSecure) {
    if (finder.matched) CFRelease(finder.matched);
    CFRelease(root);
    return hoxiFailure(@"secure_field_requires_manual_input");
   }
   if (finder.matches != 1 || !finder.matched) {
    if (finder.matched) CFRelease(finder.matched);
    CFRelease(root);
    return hoxiFailure(@"element_changed_requires_observation");
   }
   targetIsTextInput = hoxiElementIsTextInput(finder.matched);
   AXError focusErr = AXUIElementSetAttributeValue(finder.matched, kAXFocusedAttribute, kCFBooleanTrue);
   usleep(25000);
   id isFocusedVal = hoxiAXValue(finder.matched, kAXFocusedAttribute);
   confirmedFocused = ([isFocusedVal isKindOfClass:NSNumber.class] && [isFocusedVal boolValue]);
   if (!confirmedFocused) {
    id focusedEl = hoxiAXValue(root, kAXFocusedUIElementAttribute);
    confirmedFocused = (focusedEl != nil && CFEqual((__bridge CFTypeRef)focusedEl, finder.matched));
   }
   CFRelease(finder.matched);
   if (focusErr != kAXErrorSuccess && !confirmedFocused) {
    CFRelease(root);
    return hoxiFailure(@"background_input_unsupported");
   }
  } else if ([op isEqualToString:@"type"]) {
   BOOL hasPointTarget = [action[@"pointProvided"] boolValue] ||
                         [action[@"x"] doubleValue] > 0.0 ||
                         [action[@"y"] doubleValue] > 0.0;
   if (hasPointTarget) {
    CGPoint pt = CGPointMake([bounds[@"x"] doubleValue] + [action[@"x"] doubleValue],
                             [bounds[@"y"] doubleValue] + [action[@"y"] doubleValue]);
    AXUIElementRef hitEl = NULL;
    if (AXUIElementCopyElementAtPosition(root, (float)pt.x, (float)pt.y, &hitEl) == kAXErrorSuccess && hitEl) {
     BOOL hitSecure = hoxiElementIsSecure(hitEl);
     CFRelease(hitEl);
     if (hitSecure) {
      CFRelease(root);
      return hoxiFailure(@"secure_field_requires_manual_input");
     }
    }
    if (!hoxiPostBackgroundClick(pid, wid, wanted, pt, kCGMouseButtonLeft, 1, 0)) {
     CFRelease(root);
     return hoxiFailure(@"window_resized_or_closed");
    }
    didClick = YES;
    usleep(25000);
   }
  }
  if (hoxiFocusedElementIsSecure(root)) {
   CFRelease(root);
   return hoxiFailure(@"secure_field_requires_manual_input");
  }
  if ([op isEqualToString:@"type"]) {
   NSString *imagePath = [action[@"imagePath"] isKindOfClass:NSString.class] ? action[@"imagePath"] : @"";
   if ([action[@"paste"] boolValue] || imagePath.length > 0) {
    CFRelease(root);
    return hoxiFailure(@"background_input_unsupported");
   }
   if ([action[@"clear"] boolValue]) {
    BOOL canClear = hasElementTarget
                        ? (targetIsTextInput && (confirmedFocused || hoxiFocusedElementIsTextInput(root)))
                        : hoxiFocusedElementIsTextInput(root);
    if (!canClear) {
     CFRelease(root);
     return hoxiFailure(didClick ? @"type_target_focus_changed" : @"background_input_unsupported");
    }
    if (!hoxiWindowAlive(pid, wanted)) {
     CFRelease(root);
     return hoxiFailure(@"window_resized_or_closed");
    }
    hoxiPostKeyToPid(pid, 0, kCGEventFlagMaskCommand);
    usleep(25000);
    if (!hoxiWindowAlive(pid, wanted)) {
     CFRelease(root);
     return hoxiFailure(@"window_resized_or_closed");
    }
    hoxiPostKeyToPid(pid, 51, 0);
    usleep(25000);
   }
   if (!hoxiPostUnicodeTextBackground(pid, wanted, action[@"text"] ?: @"")) {
    CFRelease(root);
    return hoxiFailure(@"window_resized_or_closed");
   }
   if (trailingKey.length > 0) {
    usleep(20000);
    if (!hoxiWindowAlive(pid, wanted)) {
     CFRelease(root);
     return hoxiFailure(@"window_resized_or_closed");
    }
    hoxiPostKeyToPid(pid, trailingCode, hoxiKeyFlags(payload[@"key"]));
   }
  } else {
   hoxiPostKeyToPid(pid, trailingCode, hoxiKeyFlags(payload[@"key"]));
  }
  CFRelease(root);
  return @{};
 }

 return hoxiFailure(@"background_input_unsupported");
}

NSDictionary *hoxiUserIdle(void) {
 CFTimeInterval secs = CGEventSourceSecondsSinceLastEventType(kCGEventSourceStateCombinedSessionState, kCGAnyInputEventType);
 if (!isfinite(secs) || secs < 0) secs = 0;
 return @{ @"idleMs": @((long long)(secs * 1000.0)) };
}

NSDictionary *hoxiCursorPosition(void) {
 CGEventRef ev = CGEventCreate(NULL);
 if (!ev) return @{ @"ok": @NO };
 CGPoint p = CGEventGetLocation(ev);
 CFRelease(ev);
 if (!isfinite(p.x) || !isfinite(p.y)) return @{ @"ok": @NO };
 return @{ @"ok": @YES, @"x": @(p.x), @"y": @(p.y) };
}
