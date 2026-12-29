// Verify macOS Dock badge path normalization, truncation, and lookup precedence
// without requiring live GUI windows or Dock accessibility permissions.
#import "platform_darwin_internal.h"
#import <assert.h>

NSString *hoxiSafeSubstrPrefix(NSString *s, NSUInteger limit) {
    if (s.length <= limit) return s;
    return [s substringToIndex:limit];
}
NSString *hoxiShortText(id value, NSUInteger limit) {
    NSString *s = [value isKindOfClass:NSString.class] ? value : @"";
    return hoxiSafeSubstrPrefix(s, limit);
}
BOOL hoxiIsAXErrorValue(id v) { return !v; }
id hoxiAXValue(AXUIElementRef el, CFStringRef attr) { (void)el; (void)attr; return nil; }

#import "dock_darwin.m"

int main(void) {
    @autoreleasepool {
        // 1. Bundle path normalization across NSURL, file:// URL, trailing slash, and Contents/MacOS exec path.
        assert([hoxiNormalizeAppBundlePath([NSURL fileURLWithPath:@"/Applications/WeChat.app/"]) isEqualToString:@"/applications/wechat.app"]);
        assert([hoxiNormalizeAppBundlePath(@"file:///Applications/Telegram.app/") isEqualToString:@"/applications/telegram.app"]);
        assert([hoxiNormalizeAppBundlePath(@"/Applications/WeChat.app/Contents/MacOS/WeChat") isEqualToString:@"/applications/wechat.app"]);
        assert([hoxiNormalizeAppBundlePath(@"") isEqualToString:@""]);
        assert([hoxiNormalizeAppBundlePath(nil) isEqualToString:@""]);

        // 2. Badge text sanitization: trims whitespace, converts numbers, caps at 32 chars.
        assert([hoxiSanitizeBadgeText(@"  3 \n") isEqualToString:@"3"]);
        assert([hoxiSanitizeBadgeText(@(42)) isEqualToString:@"42"]);
        assert([hoxiSanitizeBadgeText(@"   ") isEqualToString:@""]);
        assert([hoxiSanitizeBadgeText(nil) isEqualToString:@""]);
        NSString *longBadge = @"1234567890123456789012345678901234567890";
        assert(hoxiSanitizeBadgeText(longBadge).length == 32);

        // 3. Lookup precedence: exact bundle path > exec path .app prefix > localized title fallback.
        NSDictionary<NSString *, NSString *> *badges = @{
            @"path:/applications/wechat.app": @"7",
            @"title:wechat": @"2",
            @"title:whatsapp": @"99+",
        };
        assert([hoxiLookupDockBadge(badges, @"/Applications/WeChat.app", @"/Applications/WeChat.app/Contents/MacOS/WeChat", @"WeChat") isEqualToString:@"7"]);
        assert([hoxiLookupDockBadge(badges, @"", @"/Applications/WeChat.app/Contents/MacOS/WeChat", @"微信") isEqualToString:@"7"]);
        assert([hoxiLookupDockBadge(badges, @"", @"/Other/WhatsApp.app/Contents/MacOS/WhatsApp", @"WhatsApp") isEqualToString:@"99+"]);
        assert([hoxiLookupDockBadge(badges, @"/Applications/Notes.app", @"/Applications/Notes.app/Contents/MacOS/Notes", @"Notes") isEqualToString:@""]);
    }
    return 0;
}
