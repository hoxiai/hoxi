#ifndef HOXI_COMPUTER_PLATFORM_DARWIN_INTERNAL_H
#define HOXI_COMPUTER_PLATFORM_DARWIN_INTERNAL_H

#import <Cocoa/Cocoa.h>
#import <ApplicationServices/ApplicationServices.h>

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
NSString *hoxiExtractChildLabel(NSArray *children, int depth, int *budget);
NSArray *hoxiAppWindows(pid_t pid);
id hoxiSelectedAXWindow(AXUIElementRef root, NSArray *windows, NSDictionary *selected);
CGEventFlags hoxiKeyFlags(NSDictionary *key);
CGKeyCode hoxiKeyCode(NSString *key);
void hoxiPostKeyToPid(pid_t pid, CGKeyCode code, CGEventFlags eventFlags);

NSDictionary *hoxiSemanticInput(NSDictionary *payload);
NSDictionary *hoxiBackgroundInput(NSDictionary *payload);
NSDictionary *hoxiUserIdle(void);

#endif
