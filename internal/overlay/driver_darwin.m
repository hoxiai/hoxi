//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <CoreGraphics/CoreGraphics.h>
#import <WebKit/WebKit.h>

typedef struct {
    const char *key;
    const char *title;
    const char *html;
    int x;
    int y;
    int width;
    int height;
    int minWidth;
    int minHeight;
    int maxWidth;
    int maxHeight;
    int alwaysOnTop;
    int clickThrough;
    int hideUnlockBadge;
    int excludeFromCapture;
    int focusable;
    int resizable;
    double opacity;
    int visible;
    int reloadHTML;
} HoxiOverlayParams;

extern void hoxiGoOverlayBoundsChanged(const char *key, int x, int y, int w, int h);
extern void hoxiGoOverlayClickThroughChanged(const char *key, int locked);
extern void hoxiGoOverlayClosed(const char *key);
extern void hoxiGoOverlayMessage(const char *key, const char *rawJSON);

static NSString *const kHoxiOverlayBridgeName = @"hoxiOverlay";

static NSString *hoxi_copy_utf8(const char *cstr) {
    if (cstr == NULL) {
        return nil;
    }
    return [[NSString alloc] initWithUTF8String:cstr];
}

static void hoxi_overlay_on_main(dispatch_block_t block) {
    if ([NSThread isMainThread]) {
        block();
        return;
    }
    dispatch_async(dispatch_get_main_queue(), block);
}

static CGFloat hoxi_primary_screen_height(void) {
    NSArray<NSScreen *> *screens = [NSScreen screens];
    if (screens.count > 0) {
        return [screens objectAtIndex:0].frame.size.height;
    }
    NSScreen *main = [NSScreen mainScreen];
    if (main != nil) {
        return main.frame.size.height;
    }
    CGRect bounds = CGDisplayBounds(CGMainDisplayID());
    return bounds.size.height > 0 ? bounds.size.height : 900.0;
}

static NSRect hoxi_top_left_to_cocoa(int x, int y, int w, int h) {
    CGFloat primaryH = hoxi_primary_screen_height();
    CGFloat cocoaY = primaryH - (CGFloat)y - (CGFloat)h;
    return NSMakeRect((CGFloat)x, cocoaY, (CGFloat)w, (CGFloat)h);
}

static void hoxi_cocoa_to_top_left(NSRect frame, int *outX, int *outY, int *outW, int *outH) {
    CGFloat primaryH = hoxi_primary_screen_height();
    *outX = (int)llround(frame.origin.x);
    *outY = (int)llround(primaryH - (frame.origin.y + frame.size.height));
    *outW = (int)llround(frame.size.width);
    *outH = (int)llround(frame.size.height);
}

@interface HoxiOverlayPanel : NSPanel
@property(nonatomic, assign) BOOL allowFocus;
@property(nonatomic, assign) BOOL isUnlockBadge;
@property(nonatomic, retain) NSEvent *lastLeftMouseDownEvent;
@end

@implementation HoxiOverlayPanel
- (void)dealloc {
    [_lastLeftMouseDownEvent release];
    [super dealloc];
}
- (BOOL)canBecomeKeyWindow {
    if (self.isUnlockBadge) {
        return NO;
    }
    return self.allowFocus;
}
- (BOOL)canBecomeMainWindow {
    return NO;
}
- (void)sendEvent:(NSEvent *)event {
    if (event != nil) {
        if (event.type == NSEventTypeLeftMouseDown) {
            self.lastLeftMouseDownEvent = event;
        } else if (event.type == NSEventTypeLeftMouseUp) {
            self.lastLeftMouseDownEvent = nil;
        }
    }
    [super sendEvent:event];
}
@end

@interface HoxiOverlayUnlockView : NSView
@property(nonatomic, assign) BOOL hovered;
@property(nonatomic, copy) dispatch_block_t onUnlock;
@end

@implementation HoxiOverlayUnlockView

- (void)dealloc {
    [_onUnlock release];
    [super dealloc];
}

- (void)updateTrackingAreas {
    [super updateTrackingAreas];
    for (NSTrackingArea *area in [self trackingAreas]) {
        [self removeTrackingArea:area];
    }
    NSTrackingArea *ta = [[NSTrackingArea alloc]
        initWithRect:self.bounds
             options:(NSTrackingMouseEnteredAndExited | NSTrackingActiveAlways | NSTrackingInVisibleRect)
               owner:self
            userInfo:nil];
    [self addTrackingArea:ta];
    [ta release];
}

- (void)mouseEntered:(NSEvent *)event {
    self.hovered = YES;
    [self setNeedsDisplay:YES];
}

- (void)mouseExited:(NSEvent *)event {
    self.hovered = NO;
    [self setNeedsDisplay:YES];
}

- (BOOL)acceptsFirstMouse:(NSEvent *)event {
    return YES;
}

- (void)mouseDown:(NSEvent *)event {
    if (self.onUnlock != nil) {
        self.onUnlock();
    }
}

- (void)drawRect:(NSRect)dirtyRect {
    [super drawRect:dirtyRect];
    NSRect inset = NSInsetRect(self.bounds, 1.0, 1.0);
    NSBezierPath *bg = [NSBezierPath bezierPathWithRoundedRect:inset xRadius:8.0 yRadius:8.0];
    NSColor *fill = self.hovered
        ? [NSColor colorWithSRGBRed:0.15 green:0.39 blue:0.92 alpha:0.94]
        : [NSColor colorWithSRGBRed:0.08 green:0.11 blue:0.16 alpha:0.78];
    [fill setFill];
    [bg fill];

    [[NSColor colorWithSRGBRed:1.0 green:1.0 blue:1.0 alpha:(self.hovered ? 0.45 : 0.22)] setStroke];
    bg.lineWidth = 1.0;
    [bg stroke];

    // Draw crisp lock glyph so user immediately recognizes the click-through unlock control.
    NSColor *fg = [NSColor colorWithSRGBRed:1.0 green:1.0 blue:1.0 alpha:(self.hovered ? 1.0 : 0.88)];
    [fg setStroke];
    [fg setFill];

    NSBezierPath *shackle = [NSBezierPath bezierPath];
    shackle.lineWidth = 1.6;
    CGFloat cx = NSMidX(self.bounds);
    CGFloat cy = NSMidY(self.bounds);
    [shackle appendBezierPathWithArcWithCenter:NSMakePoint(cx, cy + 2.5)
                                        radius:3.5
                                    startAngle:0.0
                                      endAngle:180.0
                                     clockwise:NO];
    [shackle stroke];

    NSRect body = NSMakeRect(cx - 5.0, cy - 6.0, 10.0, 7.5);
    NSBezierPath *lockBody = [NSBezierPath bezierPathWithRoundedRect:body xRadius:2.0 yRadius:2.0];
    [lockBody fill];
}
@end

@interface HoxiOverlayInstance : NSObject <WKScriptMessageHandler, WKNavigationDelegate, WKUIDelegate, NSWindowDelegate>
@property(nonatomic, copy) NSString *key;
@property(nonatomic, retain) HoxiOverlayPanel *panel;
@property(nonatomic, retain) HoxiOverlayPanel *unlockPanel;
@property(nonatomic, retain) WKWebView *webView;
@property(nonatomic, assign) BOOL closing;
@property(nonatomic, assign) BOOL applyingBounds;
@property(nonatomic, assign) BOOL clickThrough;
@property(nonatomic, assign) BOOL hideUnlockBadge;
- (void)syncUnlockBadgeFrame;
- (void)applyClickThrough:(BOOL)locked notifyGo:(BOOL)notify;
- (void)teardown;
@end

static NSMutableDictionary<NSString *, HoxiOverlayInstance *> *hoxi_overlay_registry(void) {
    static NSMutableDictionary<NSString *, HoxiOverlayInstance *> *reg = nil;
    if (reg == nil) {
        reg = [[NSMutableDictionary alloc] init];
    }
    return reg;
}

@implementation HoxiOverlayInstance

- (void)dealloc {
    [self teardown];
    [_key release];
    [_panel release];
    [_unlockPanel release];
    [_webView release];
    [super dealloc];
}

- (void)teardown {
    if (self.closing) {
        return;
    }
    self.closing = YES;
    if (self.unlockPanel != nil) {
        if ([self.unlockPanel.contentView isKindOfClass:[HoxiOverlayUnlockView class]]) {
            ((HoxiOverlayUnlockView *)self.unlockPanel.contentView).onUnlock = nil;
        }
        if (self.panel != nil) {
            [self.panel removeChildWindow:self.unlockPanel];
        }
        [self.unlockPanel orderOut:nil];
        [self.unlockPanel close];
        self.unlockPanel = nil;
    }
    if (self.webView != nil) {
        [self.webView.configuration.userContentController removeScriptMessageHandlerForName:kHoxiOverlayBridgeName];
        self.webView.navigationDelegate = nil;
        self.webView.UIDelegate = nil;
        [self.webView stopLoading];
        [self.webView removeFromSuperview];
        self.webView = nil;
    }
    if (self.panel != nil) {
        self.panel.lastLeftMouseDownEvent = nil;
        self.panel.delegate = nil;
        [self.panel orderOut:nil];
        [self.panel close];
        self.panel = nil;
    }
}

- (void)ensureUnlockBadge {
    if (self.unlockPanel != nil || self.panel == nil) {
        return;
    }
    HoxiOverlayPanel *badge = [[HoxiOverlayPanel alloc]
        initWithContentRect:NSMakeRect(0, 0, 28, 28)
                  styleMask:(NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel)
                    backing:NSBackingStoreBuffered
                      defer:NO];
    badge.allowFocus = NO;
    badge.isUnlockBadge = YES;
    badge.opaque = NO;
    badge.backgroundColor = [NSColor clearColor];
    badge.hasShadow = NO;
    badge.hidesOnDeactivate = NO;
    badge.floatingPanel = YES;
    badge.ignoresMouseEvents = NO;
    badge.releasedWhenClosed = NO;
    badge.collectionBehavior = self.panel.collectionBehavior;
    badge.sharingType = self.panel.sharingType;
    badge.level = self.panel.level + 1;

    HoxiOverlayUnlockView *uv = [[HoxiOverlayUnlockView alloc] initWithFrame:NSMakeRect(0, 0, 28, 28)];
    uv.toolTip = @"Click to unlock floating overlay";
    __block HoxiOverlayInstance *weakSelf = self;
    uv.onUnlock = ^{
        if (weakSelf != nil && !weakSelf.closing) {
            [weakSelf applyClickThrough:NO notifyGo:YES];
        }
    };
    badge.contentView = uv;
    [uv release];

    self.unlockPanel = badge;
    [badge release];
}

- (void)syncUnlockBadgeFrame {
    if (self.unlockPanel == nil || self.panel == nil) {
        return;
    }
    NSRect pf = self.panel.frame;
    CGFloat size = 28.0;
    NSRect bf = NSMakeRect(NSMaxX(pf) - size - 8.0, NSMaxY(pf) - size - 8.0, size, size);
    [self.unlockPanel setFrame:bf display:YES];
    self.unlockPanel.sharingType = self.panel.sharingType;
    self.unlockPanel.level = self.panel.level + 1;
}

- (void)applyClickThrough:(BOOL)locked notifyGo:(BOOL)notify {
    self.clickThrough = locked;
    if (self.panel != nil) {
        self.panel.ignoresMouseEvents = locked;
    }
    if (locked && !self.hideUnlockBadge && self.panel != nil && self.panel.isVisible) {
        [self ensureUnlockBadge];
        [self syncUnlockBadgeFrame];
        if (self.unlockPanel.parentWindow == nil) {
            [self.panel addChildWindow:self.unlockPanel ordered:NSWindowAbove];
        }
        [self.unlockPanel orderFrontRegardless];
    } else if (self.unlockPanel != nil) {
        if (self.panel != nil && self.unlockPanel.parentWindow == self.panel) {
            [self.panel removeChildWindow:self.unlockPanel];
        }
        [self.unlockPanel orderOut:nil];
    }
    if (notify && self.key != nil) {
        hoxiGoOverlayClickThroughChanged([self.key UTF8String], locked ? 1 : 0);
    }
}

- (void)startNativeDrag {
    if (self.closing || self.panel == nil || self.clickThrough) {
        return;
    }
    // Abort if the primary mouse button was already released before WKWebView XPC returned.
    if (([NSEvent pressedMouseButtons] & 1) == 0) {
        return;
    }
    NSEvent *ev = self.panel.lastLeftMouseDownEvent;
    if (ev == nil || ev.window != self.panel) {
        NSEvent *cur = [NSApp currentEvent];
        if (cur != nil && cur.window == self.panel &&
            (cur.type == NSEventTypeLeftMouseDown || cur.type == NSEventTypeLeftMouseDragged)) {
            ev = cur;
        }
    }
    if (ev != nil) {
        [self.panel performWindowDragWithEvent:ev];
    }
}

- (void)userContentController:(WKUserContentController *)userContentController
      didReceiveScriptMessage:(WKScriptMessage *)message {
    if (self.closing || self.key == nil) {
        return;
    }
    id body = message.body;
    NSString *jsonStr = nil;
    if ([body isKindOfClass:[NSString class]]) {
        jsonStr = (NSString *)body;
    } else if ([NSJSONSerialization isValidJSONObject:body]) {
        NSData *data = [NSJSONSerialization dataWithJSONObject:body options:0 error:nil];
        if (data != nil) {
            jsonStr = [[[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding] autorelease];
        }
    }
    if (jsonStr == nil || jsonStr.length == 0) {
        return;
    }
    // Fast-path native window drag synchronously while [NSApp currentEvent] is still the live mouseDown.
    if ([jsonStr isEqualToString:@"{\"__hoxiNativeDrag\":true}"]) {
        [self startNativeDrag];
        return;
    }
    hoxiGoOverlayMessage([self.key UTF8String], [jsonStr UTF8String]);
}

- (void)webView:(WKWebView *)webView
    decidePolicyForNavigationAction:(WKNavigationAction *)navigationAction
                    decisionHandler:(void (^)(WKNavigationActionPolicy))decisionHandler {
    NSURL *url = navigationAction.request.URL;
    if (url == nil || [[url absoluteString] isEqualToString:@"about:blank"]) {
        decisionHandler(WKNavigationActionPolicyAllow);
        return;
    }
    decisionHandler(WKNavigationActionPolicyCancel);
}

- (WKWebView *)webView:(WKWebView *)webView
    createWebViewWithConfiguration:(WKWebViewConfiguration *)configuration
               forNavigationAction:(WKNavigationAction *)navigationAction
                    windowFeatures:(WKWindowFeatures *)windowFeatures {
    return nil;
}

- (void)reportBounds {
    if (self.closing || self.applyingBounds || self.panel == nil || self.key == nil) {
        return;
    }
    [self syncUnlockBadgeFrame];
    int x = 0, y = 0, w = 0, h = 0;
    hoxi_cocoa_to_top_left(self.panel.frame, &x, &y, &w, &h);
    if (w > 0 && h > 0) {
        hoxiGoOverlayBoundsChanged([self.key UTF8String], x, y, w, h);
    }
}

- (void)windowDidMove:(NSNotification *)notification {
    [self reportBounds];
}

- (void)windowDidResize:(NSNotification *)notification {
    [self reportBounds];
}

- (void)windowWillClose:(NSNotification *)notification {
    if (self.closing || self.key == nil) {
        return;
    }
    [[self retain] autorelease];
    NSString *keyCopy = [[self.key copy] autorelease];
    [hoxi_overlay_registry() removeObjectForKey:keyCopy];
    [self teardown];
    hoxiGoOverlayClosed([keyCopy UTF8String]);
}

@end

static void hoxi_apply_params(HoxiOverlayInstance *inst, const HoxiOverlayParams *p, BOOL reloadHTML) {
    HoxiOverlayPanel *panel = inst.panel;
    if (panel == nil) {
        return;
    }
    panel.title = p->title != NULL ? [NSString stringWithUTF8String:p->title] : @"Hoxi Overlay";
    panel.allowFocus = p->focusable != 0;
    panel.becomesKeyOnlyIfNeeded = (p->focusable == 0);
    panel.level = p->alwaysOnTop != 0 ? NSFloatingWindowLevel : NSNormalWindowLevel;
    panel.sharingType = p->excludeFromCapture != 0 ? NSWindowSharingNone : NSWindowSharingReadOnly;
    panel.alphaValue = (CGFloat)(p->opacity > 0.0 ? p->opacity : 1.0);

    NSWindowStyleMask mask = NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel;
    if (p->resizable != 0) {
        mask |= NSWindowStyleMaskResizable;
    }
    if (panel.styleMask != mask) {
        panel.styleMask = mask;
    }

    panel.minSize = NSMakeSize((CGFloat)p->minWidth, (CGFloat)p->minHeight);
    panel.maxSize = NSMakeSize((CGFloat)p->maxWidth, (CGFloat)p->maxHeight);

    NSRect targetFrame = hoxi_top_left_to_cocoa(p->x, p->y, p->width, p->height);
    inst.applyingBounds = YES;
    [panel setFrame:targetFrame display:YES];
    inst.applyingBounds = NO;

    if (reloadHTML && p->html != NULL && inst.webView != nil) {
        NSString *htmlStr = [NSString stringWithUTF8String:p->html];
        if (htmlStr != nil) {
            [inst.webView loadHTMLString:htmlStr baseURL:nil];
        }
    }

    if (p->visible != 0) {
        if (p->focusable != 0) {
            [panel makeKeyAndOrderFront:nil];
        } else {
            [panel orderFrontRegardless];
        }
    } else {
        [panel orderOut:nil];
    }

    inst.hideUnlockBadge = (p->hideUnlockBadge != 0);
    [inst applyClickThrough:(p->clickThrough != 0) notifyGo:NO];
    [inst syncUnlockBadgeFrame];
}

void hoxi_overlay_primary_work_area(int *outX, int *outY, int *outW, int *outH) {
    if (outX == NULL || outY == NULL || outW == NULL || outH == NULL) {
        return;
    }
    *outX = 0;
    *outY = 0;
    *outW = 1440;
    *outH = 900;
    __block BOOL gotVisible = NO;
    __block int vx = 0, vy = 0, vw = 0, vh = 0;
    dispatch_block_t readVisible = ^{
        @autoreleasepool {
            NSScreen *screen = [NSScreen mainScreen];
            if (screen == nil && [NSScreen screens].count > 0) {
                screen = [[NSScreen screens] objectAtIndex:0];
            }
            if (screen != nil) {
                hoxi_cocoa_to_top_left(screen.visibleFrame, &vx, &vy, &vw, &vh);
                gotVisible = (vw > 0 && vh > 0);
            }
        }
    };
    if ([NSThread isMainThread]) {
        readVisible();
    } else if (NSApp != nil && [NSApp isRunning]) {
        dispatch_sync(dispatch_get_main_queue(), readVisible);
    }
    if (gotVisible) {
        *outX = vx;
        *outY = vy;
        *outW = vw;
        *outH = vh;
        return;
    }
    @autoreleasepool {
        CGRect bounds = CGDisplayBounds(CGMainDisplayID());
        if (bounds.size.width > 0 && bounds.size.height > 0) {
            *outX = (int)bounds.origin.x;
            *outY = (int)bounds.origin.y;
            *outW = (int)bounds.size.width;
            *outH = (int)bounds.size.height;
        }
    }
}

int hoxi_overlay_open_or_update(const HoxiOverlayParams *params) {
    if (params == NULL || params->key == NULL) {
        return 0;
    }
    NSString *key = hoxi_copy_utf8(params->key);
    if (key == nil) {
        return 0;
    }
    NSString *title = hoxi_copy_utf8(params->title);
    if (title == nil) {
        title = [@"Hoxi Overlay" copy];
    }
    NSString *html = hoxi_copy_utf8(params->html);
    if (params->html != NULL && html == nil) {
        [key release];
        [title release];
        return 0;
    }
    HoxiOverlayParams copyParams = *params;

    hoxi_overlay_on_main(^{
        @autoreleasepool {
            NSMutableDictionary<NSString *, HoxiOverlayInstance *> *reg = hoxi_overlay_registry();
            HoxiOverlayInstance *inst = [reg objectForKey:key];
            if (inst == nil) {
                inst = [[HoxiOverlayInstance alloc] init];
                inst.key = key;

                NSRect frame = hoxi_top_left_to_cocoa(copyParams.x, copyParams.y, copyParams.width, copyParams.height);
                NSWindowStyleMask mask = NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel;
                if (copyParams.resizable != 0) {
                    mask |= NSWindowStyleMaskResizable;
                }
                HoxiOverlayPanel *panel = [[HoxiOverlayPanel alloc]
                    initWithContentRect:frame
                              styleMask:mask
                                backing:NSBackingStoreBuffered
                                  defer:NO];
                panel.opaque = NO;
                panel.backgroundColor = [NSColor clearColor];
                panel.hasShadow = NO;
                panel.hidesOnDeactivate = NO;
                panel.floatingPanel = YES;
                panel.releasedWhenClosed = NO;
                panel.collectionBehavior = (NSWindowCollectionBehaviorCanJoinAllSpaces |
                                            NSWindowCollectionBehaviorFullScreenAuxiliary |
                                            NSWindowCollectionBehaviorIgnoresCycle);
                panel.delegate = inst;

                WKWebViewConfiguration *cfg = [[WKWebViewConfiguration alloc] init];
                cfg.websiteDataStore = [WKWebsiteDataStore nonPersistentDataStore];
                WKUserContentController *ucc = [[WKUserContentController alloc] init];
                [ucc addScriptMessageHandler:inst name:kHoxiOverlayBridgeName];
                cfg.userContentController = ucc;
                [ucc release];

                WKWebView *wv = [[WKWebView alloc] initWithFrame:NSMakeRect(0, 0, frame.size.width, frame.size.height)
                                                   configuration:cfg];
                [cfg release];
                wv.autoresizingMask = (NSViewWidthSizable | NSViewHeightSizable);
                wv.navigationDelegate = inst;
                wv.UIDelegate = inst;
                wv.allowsBackForwardNavigationGestures = NO;
                [wv setValue:@NO forKey:@"drawsBackground"];

                panel.contentView = wv;
                inst.panel = panel;
                inst.webView = wv;
                [panel release];
                [wv release];

                [reg setObject:inst forKey:key];
                [inst release];
            }
            HoxiOverlayParams live = copyParams;
            live.key = [key UTF8String];
            live.title = [title UTF8String];
            live.html = html != nil ? [html UTF8String] : NULL;
            hoxi_apply_params(inst, &live, html != nil);
            [key release];
            [title release];
            [html release];
        }
    });
    return 1;
}

int hoxi_overlay_update(const HoxiOverlayParams *params) {
    if (params == NULL || params->key == NULL) {
        return 0;
    }
    NSString *key = hoxi_copy_utf8(params->key);
    if (key == nil) {
        return 0;
    }
    NSString *title = hoxi_copy_utf8(params->title);
    if (title == nil) {
        title = [@"Hoxi Overlay" copy];
    }
    NSString *html = (params->reloadHTML != 0 && params->html != NULL) ? hoxi_copy_utf8(params->html) : nil;
    if (params->reloadHTML != 0 && params->html != NULL && html == nil) {
        [key release];
        [title release];
        return 0;
    }
    HoxiOverlayParams copyParams = *params;

    hoxi_overlay_on_main(^{
        @autoreleasepool {
            HoxiOverlayInstance *inst = [hoxi_overlay_registry() objectForKey:key];
            if (inst != nil && !inst.closing) {
                HoxiOverlayParams live = copyParams;
                live.key = [key UTF8String];
                live.title = [title UTF8String];
                live.html = html != nil ? [html UTF8String] : NULL;
                hoxi_apply_params(inst, &live, copyParams.reloadHTML != 0 && html != nil);
            }
            [key release];
            [title release];
            [html release];
        }
    });
    return 1;
}

void hoxi_overlay_close(const char *cKey) {
    if (cKey == NULL) {
        return;
    }
    NSString *key = hoxi_copy_utf8(cKey);
    if (key == nil) {
        return;
    }
    hoxi_overlay_on_main(^{
        @autoreleasepool {
            NSMutableDictionary<NSString *, HoxiOverlayInstance *> *reg = hoxi_overlay_registry();
            HoxiOverlayInstance *inst = [[reg objectForKey:key] retain];
            if (inst != nil) {
                [reg removeObjectForKey:key];
                [inst teardown];
                [inst release];
            }
            [key release];
        }
    });
}

void hoxi_overlay_start_drag(const char *cKey) {
    if (cKey == NULL) {
        return;
    }
    NSString *key = hoxi_copy_utf8(cKey);
    if (key == nil) {
        return;
    }
    hoxi_overlay_on_main(^{
        @autoreleasepool {
            HoxiOverlayInstance *inst = [hoxi_overlay_registry() objectForKey:key];
            if (inst != nil) {
                [inst startNativeDrag];
            }
            [key release];
        }
    });
}

void hoxi_overlay_dispatch_json(const char *cKey, const char *cJSON) {
    if (cKey == NULL || cJSON == NULL) {
        return;
    }
    NSString *key = hoxi_copy_utf8(cKey);
    NSString *raw = hoxi_copy_utf8(cJSON);
    if (key == nil || raw == nil) {
        [key release];
        [raw release];
        return;
    }
    hoxi_overlay_on_main(^{
        @autoreleasepool {
            HoxiOverlayInstance *inst = [hoxi_overlay_registry() objectForKey:key];
            if (inst != nil && !inst.closing && inst.webView != nil) {
                NSArray *wrapped = [NSArray arrayWithObject:raw];
                NSData *encoded = [NSJSONSerialization dataWithJSONObject:wrapped options:0 error:nil];
                if (encoded != nil && encoded.length >= 2) {
                    NSString *literalArr = [[[NSString alloc] initWithData:encoded encoding:NSUTF8StringEncoding] autorelease];
                    NSString *script = [NSString stringWithFormat:
                        @"try{if(window.__hoxiOverlayReceive){window.__hoxiOverlayReceive((%@)[0]);}}catch(_){}",
                        literalArr];
                    [inst.webView evaluateJavaScript:script completionHandler:nil];
                }
            }
            [key release];
            [raw release];
        }
    });
}
