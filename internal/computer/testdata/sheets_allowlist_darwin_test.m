// Verify macOS attached AXSheet XPC panel allowlist without requiring live GUI windows.
#import "platform_darwin_internal.h"
#import <assert.h>

id hoxiAXValue(AXUIElementRef el, CFStringRef attr) { (void)el; (void)attr; return nil; }
NSArray *hoxiAppWindows(pid_t pid) { (void)pid; return @[]; }
id hoxiSelectedAXWindow(AXUIElementRef root, NSArray *windows, NSDictionary *selected) {
    (void)root; (void)windows; (void)selected; return nil;
}
CGRect hoxiAXRect(AXUIElementRef el) { (void)el; return CGRectZero; }

#import "sheets_darwin.m"

int main(void) {
    @autoreleasepool {
        // Allowlisted per-app XPC Open/Save/Print panel services only.
        assert(hoxiIsAllowedPanelBundleID(@"com.apple.appkit.xpc.openAndSavePanelService"));
        assert(hoxiIsAllowedPanelBundleID(@"COM.APPLE.APPKIT.XPC.OPENANDSAVEPANELSERVICE"));
        assert(hoxiIsAllowedPanelBundleID(@"com.apple.print.PMPrinterProxy"));

        // Strictly reject security/system/credential/terminal apps and empty/nil values.
        assert(!hoxiIsAllowedPanelBundleID(nil));
        assert(!hoxiIsAllowedPanelBundleID(@""));
        assert(!hoxiIsAllowedPanelBundleID(@"com.apple.SecurityAgent"));
        assert(!hoxiIsAllowedPanelBundleID(@"com.apple.systempreferences"));
        assert(!hoxiIsAllowedPanelBundleID(@"com.apple.keychainaccess"));
        assert(!hoxiIsAllowedPanelBundleID(@"com.apple.Terminal"));
        assert(!hoxiIsAllowedPanelBundleID(@"com.apple.appkit.xpc.openAndSavePanelService.evil"));
    }
    return 0;
}
