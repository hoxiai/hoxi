#ifndef HOXI_COMPUTER_PLATFORM_DARWIN_INTERNAL_H
#define HOXI_COMPUTER_PLATFORM_DARWIN_INTERNAL_H

#import <Cocoa/Cocoa.h>
#import <ApplicationServices/ApplicationServices.h>

#define HOXI_COMPUTER_SYNTHETIC_EVENT_TAG 0x484F5849LL

NSDictionary *hoxiFailure(NSString *message);
NSString *hoxiSafeSubstrPrefix(NSString *s, NSUInteger limit);
NSString *hoxiShortText(id value, NSUInteger limit);
NSString *hoxiShortValueText(id value, NSUInteger limit);
BOOL hoxiIsAXErrorValue(id v);
id hoxiAXValue(AXUIElementRef el, CFStringRef name);
CGRect hoxiAXRectFromValues(id pos, id size);
CGRect hoxiAXRect(AXUIElementRef el);
NSArray *hoxiAXBatchAttributes(void);
BOOL hoxiIsInteractiveRole(NSString *role, NSString *subrole);
BOOL hoxiNodeSupportsPress(AXUIElementRef node);
NSString *hoxiExtractChildLabel(NSArray *children, int depth, int *budget);
NSArray *hoxiAppWindows(pid_t pid);
id hoxiSelectedAXWindow(AXUIElementRef root, NSArray *windows, NSDictionary *selected);
CGEventFlags hoxiKeyFlags(NSDictionary *key);
CGEventFlags hoxiModifiersFlags(id modifiers);
CGKeyCode hoxiKeyCode(NSString *key);
void hoxiPostKeyToPid(pid_t pid, CGKeyCode code, CGEventFlags eventFlags);
BOOL hoxiFrontIs(pid_t pid);
BOOL hoxiPostUnicodeText(pid_t pid, NSString *raw);
NSDictionary *hoxiPasteForeground(pid_t pid, NSString *text, NSString *imagePath);

NSDictionary *hoxiPermissions(NSDictionary *request);
NSDictionary *hoxiSemanticInput(NSDictionary *payload);
NSDictionary *hoxiBackgroundInput(NSDictionary *payload);
NSDictionary *hoxiUserIdle(void);
NSDictionary *hoxiCursorPosition(void);
NSDictionary *hoxiCaptureWindow(CGWindowID windowID, double minCaptureEpochSec);
NSDictionary *hoxiCaptureWindowRegion(NSDictionary *payload);
NSDictionary *hoxiOCRRecognize(NSDictionary *payload);
NSDictionary *hoxiListMenus(NSDictionary *payload);
NSDictionary *hoxiTriggerMenu(NSDictionary *payload);
BOOL hoxiIsAllowedPanelBundleID(NSString *bundleID);
BOOL hoxiIsAllowedPanelPID(pid_t candidatePID, pid_t ownerPID);
NSArray *hoxiAllAttachedSheetsForWindow(AXUIElementRef axWindow, pid_t ownerPID);
NSArray *hoxiAttachedSheetsForWindow(AXUIElementRef axWindow, pid_t ownerPID);
BOOL hoxiPointInAttachedPanel(CGPoint point, pid_t candidatePID, pid_t ownerPID, NSString *windowID);
void hoxiReleaseCaptureCache(CGWindowID windowID);
NSString *hoxiNormalizeAppBundlePath(id raw);
NSString *hoxiSanitizeBadgeText(id raw);
NSDictionary<NSString *, NSString *> *hoxiDockBadges(void);
NSString *hoxiLookupDockBadge(NSDictionary<NSString *, NSString *> *badges, NSString *bundlePath, NSString *execPath, NSString *name);
NSDictionary *hoxiAppBadge(NSDictionary *payload);
BOOL hoxiEnableEnhancedAX(AXUIElementRef root);

#endif
