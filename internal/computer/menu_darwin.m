//go:build darwin && cgo

#import "platform_darwin_internal.h"

static NSString *hoxiNormalizeMenuLabel(NSString *raw) {
 if (![raw isKindOfClass:NSString.class]) return @"";
 NSString *s = [raw stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
 s = [s stringByReplacingOccurrencesOfString:@"…" withString:@"..."];
 return s.lowercaseString;
}

static NSString *hoxiMenuShortcut(AXUIElementRef item) {
 NSString *ch = hoxiShortText(hoxiAXValue(item, CFSTR("AXMenuItemCmdChar")), 16);
 if (!ch.length) return @"";
 id modVal = hoxiAXValue(item, CFSTR("AXMenuItemCmdModifiers"));
 int mods = [modVal isKindOfClass:NSNumber.class] ? [modVal intValue] : 0;
 // Carbon menu modifier bits: 0 = Command, 1 = Shift, 2 = Option, 4 = Control, 8 = no Command.
 NSMutableArray *parts = [NSMutableArray array];
 if (mods & 4) [parts addObject:@"Control"];
 if (mods & 2) [parts addObject:@"Alt"];
 if (mods & 1) [parts addObject:@"Shift"];
 if ((mods & 8) == 0) [parts addObject:@"Meta"];
 [parts addObject:ch];
 return [parts componentsJoinedByString:@"+"];
}

typedef struct {
 int count;
 int maxCount;
 CFAbsoluteTime deadline;
} HoxiMenuWalker;

static NSArray *hoxiCollectMenuChildren(AXUIElementRef menuEl, NSArray<NSString *> *prefix, int depth, HoxiMenuWalker *w) {
 if (depth > 3 || w->count >= w->maxCount || CFAbsoluteTimeGetCurrent() >= w->deadline) {
  return @[];
 }
 id children = hoxiAXValue(menuEl, kAXChildrenAttribute);
 if (![children isKindOfClass:NSArray.class]) return @[];
 NSMutableArray *out = [NSMutableArray array];
 for (id child in (NSArray *)children) {
  if (w->count >= w->maxCount || CFAbsoluteTimeGetCurrent() >= w->deadline) break;
  AXUIElementRef itemRef = (__bridge AXUIElementRef)child;
  NSString *role = hoxiShortText(hoxiAXValue(itemRef, kAXRoleAttribute), 64);
  if (![role isEqualToString:@"AXMenuItem"] && ![role isEqualToString:@"AXMenuBarItem"]) continue;
  NSString *title = hoxiShortText(hoxiAXValue(itemRef, kAXTitleAttribute), 128);
  title = [title stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
  if (!title.length) continue;
  id enabledVal = hoxiAXValue(itemRef, kAXEnabledAttribute);
  BOOL enabled = ![enabledVal isKindOfClass:NSNumber.class] || [enabledVal boolValue];

  NSArray<NSString *> *path = [prefix arrayByAddingObject:title];
  w->count++;

  NSMutableDictionary *entry = [@{
   @"title": title,
   @"path": path,
   @"enabled": @(enabled),
  } mutableCopy];
  NSString *shortcut = hoxiMenuShortcut(itemRef);
  if (shortcut.length) entry[@"shortcut"] = shortcut;

  // Nested AXMenu is typically the sole child of an AXMenuBarItem or submenu AXMenuItem.
  if (depth < 3) {
   id subChildren = hoxiAXValue(itemRef, kAXChildrenAttribute);
   if ([subChildren isKindOfClass:NSArray.class]) {
    for (id sc in (NSArray *)subChildren) {
     AXUIElementRef subRef = (__bridge AXUIElementRef)sc;
     NSString *subRole = hoxiShortText(hoxiAXValue(subRef, kAXRoleAttribute), 64);
     if ([subRole isEqualToString:@"AXMenu"]) {
      NSArray *nested = hoxiCollectMenuChildren(subRef, path, depth + 1, w);
      if (nested.count > 0) entry[@"children"] = nested;
      break;
     }
    }
   }
  }
  [out addObject:entry];
 }
 return out;
}

NSDictionary *hoxiListMenus(NSDictionary *payload) {
 pid_t pid = [payload[@"pid"] intValue];
 if (pid <= 0) return hoxiFailure(@"target_app_changed");
 AXUIElementRef root = AXUIElementCreateApplication(pid);
 AXUIElementSetMessagingTimeout(root, 0.3);
 id menuBar = hoxiAXValue(root, kAXMenuBarAttribute);
 CFRelease(root);
 if (!menuBar) {
  return @{ @"items": @[] };
 }
 id topItems = hoxiAXValue((__bridge AXUIElementRef)menuBar, kAXChildrenAttribute);
 if (![topItems isKindOfClass:NSArray.class]) {
  return @{ @"items": @[] };
 }
 HoxiMenuWalker walker = {
  .count = 0,
  .maxCount = 260,
  .deadline = CFAbsoluteTimeGetCurrent() + 1.2,
 };
 NSMutableArray *result = [NSMutableArray array];
 NSUInteger idx = 0;
 for (id top in (NSArray *)topItems) {
  if (walker.count >= walker.maxCount || CFAbsoluteTimeGetCurrent() >= walker.deadline) break;
  AXUIElementRef topRef = (__bridge AXUIElementRef)top;
  NSString *title = hoxiShortText(hoxiAXValue(topRef, kAXTitleAttribute), 128);
  title = [title stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
  // Skip the global Apple system menu at index 0.
  if (idx == 0 && (!title.length || [title isEqualToString:@"Apple"])) {
   idx++;
   continue;
  }
  idx++;
  if (!title.length) continue;
  walker.count++;
  NSArray<NSString *> *path = @[title];
  NSMutableDictionary *entry = [@{
   @"title": title,
   @"path": path,
   @"enabled": @YES,
  } mutableCopy];
  id subChildren = hoxiAXValue(topRef, kAXChildrenAttribute);
  if ([subChildren isKindOfClass:NSArray.class]) {
   for (id sc in (NSArray *)subChildren) {
    AXUIElementRef subRef = (__bridge AXUIElementRef)sc;
    NSString *subRole = hoxiShortText(hoxiAXValue(subRef, kAXRoleAttribute), 64);
    if ([subRole isEqualToString:@"AXMenu"]) {
     NSArray *nested = hoxiCollectMenuChildren(subRef, path, 1, &walker);
     if (nested.count > 0) entry[@"children"] = nested;
     break;
    }
   }
  }
  [result addObject:entry];
 }
 return @{ @"items": result };
}

static AXUIElementRef hoxiMatchMenuChild(AXUIElementRef container, NSString *segment, BOOL skipAppleFirst) {
 id children = hoxiAXValue(container, kAXChildrenAttribute);
 if (![children isKindOfClass:NSArray.class]) return NULL;
 NSString *want = hoxiNormalizeMenuLabel(segment);
 AXUIElementRef fuzzy = NULL;
 NSUInteger idx = 0;
 for (id child in (NSArray *)children) {
  AXUIElementRef ref = (__bridge AXUIElementRef)child;
  NSString *title = hoxiShortText(hoxiAXValue(ref, kAXTitleAttribute), 128);
  if (skipAppleFirst && idx == 0 && (!title.length || [title isEqualToString:@"Apple"])) {
   idx++;
   continue;
  }
  idx++;
  NSString *norm = hoxiNormalizeMenuLabel(title);
  if (!norm.length) continue;
  if ([norm isEqualToString:want]) {
   if (fuzzy) CFRelease(fuzzy);
   return (AXUIElementRef)CFRetain(ref);
  }
  if (!fuzzy && ([norm hasPrefix:want] || [[norm stringByReplacingOccurrencesOfString:@"..." withString:@""] isEqualToString:want])) {
   fuzzy = (AXUIElementRef)CFRetain(ref);
  }
 }
 return fuzzy;
}

static AXUIElementRef hoxiFirstSubmenu(AXUIElementRef itemRef) {
 id subChildren = hoxiAXValue(itemRef, kAXChildrenAttribute);
 if (![subChildren isKindOfClass:NSArray.class]) return NULL;
 for (id sc in (NSArray *)subChildren) {
  AXUIElementRef subRef = (__bridge AXUIElementRef)sc;
  NSString *subRole = hoxiShortText(hoxiAXValue(subRef, kAXRoleAttribute), 64);
  if ([subRole isEqualToString:@"AXMenu"]) {
   return (AXUIElementRef)CFRetain(subRef);
  }
 }
 return NULL;
}

NSDictionary *hoxiTriggerMenu(NSDictionary *payload) {
 pid_t pid = [payload[@"pid"] intValue];
 NSArray *path = [payload[@"path"] isKindOfClass:NSArray.class] ? payload[@"path"] : nil;
 if (pid <= 0 || !path.count) return hoxiFailure(@"invalid_menu_path");

 AXUIElementRef root = AXUIElementCreateApplication(pid);
 AXUIElementSetMessagingTimeout(root, 0.4);
 id menuBar = hoxiAXValue(root, kAXMenuBarAttribute);
 CFRelease(root);
 if (!menuBar) return hoxiFailure(@"menu_item_not_found");

 AXUIElementRef currentContainer = (AXUIElementRef)CFRetain((__bridge CFTypeRef)menuBar);
 AXUIElementRef targetItem = NULL;

 for (NSUInteger i = 0; i < path.count; i++) {
  NSString *seg = [path[i] isKindOfClass:NSString.class] ? path[i] : @"";
  AXUIElementRef matched = hoxiMatchMenuChild(currentContainer, seg, i == 0);
  CFRelease(currentContainer);
  currentContainer = NULL;
  if (!matched) {
   return hoxiFailure(@"menu_item_not_found");
  }
  if (i + 1 == path.count) {
   targetItem = matched;
   break;
  }
  AXUIElementRef submenu = hoxiFirstSubmenu(matched);
  CFRelease(matched);
  if (!submenu) {
   return hoxiFailure(@"menu_item_not_found");
  }
  currentContainer = submenu;
 }
 if (currentContainer) CFRelease(currentContainer);
 if (!targetItem) return hoxiFailure(@"menu_item_not_found");

 id enabledVal = hoxiAXValue(targetItem, kAXEnabledAttribute);
 if ([enabledVal isKindOfClass:NSNumber.class] && ![enabledVal boolValue]) {
  CFRelease(targetItem);
  return hoxiFailure(@"element_disabled");
 }
 AXError err = AXUIElementPerformAction(targetItem, kAXPressAction);
 CFRelease(targetItem);
 if (err != kAXErrorSuccess) {
  return hoxiFailure(@"menu_action_failed");
 }
 return @{};
}
