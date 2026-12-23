//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include <signal.h>
#include <stdlib.h>
#include <unistd.h>

extern WKWebView *hoxi_main_webview(void);
extern pid_t hoxi_webview_webcontent_pid(WKWebView *view);
extern int hoxiGoWebViewWatchdogTick(int eligible, unsigned long long *outSeq, int *outHungSecs);
extern int hoxiGoWebViewWatchdogPong(unsigned long long seq);
extern void hoxiGoWebViewWatchdogProbeCancelled(unsigned long long seq);
extern void hoxiGoWebViewWatchdogDecision(int reload, int pid);
extern void hoxiGoWebViewWatchdogPromptAborted(void);
extern void hoxiGoWebViewWatchdogCopy(int hungSecs, char **outTitle, char **outMessage, char **outReloadBtn, char **outWaitBtn);

static dispatch_source_t watchdogTimer;
static id watchdogBecomeActiveObserver;
static NSWindow *watchdogHostWindow;
static NSWindow *watchdogSheetWindow;

static BOOL hoxi_webview_watchdog_eligible(WKWebView *view, BOOL ownSheetOpen) {
    if (view == nil || view.loading) return NO;
    NSWindow *win = view.window;
    if (win == nil || !win.visible || win.miniaturized) return NO;
    if ((win.occlusionState & NSWindowOcclusionStateVisible) == 0) return NO;
    if (NSApp == nil) return NO;
    if (!ownSheetOpen && ![NSApp isActive]) return NO;
    if ([NSApp modalWindow] != nil) return NO;
    if (win.attachedSheet != nil && !ownSheetOpen) return NO;
    return YES;
}

void hoxi_webview_watchdog_dismiss_sheet(void) {
    void (^dismiss)(void) = ^{
        @autoreleasepool {
            if (watchdogHostWindow != nil && watchdogSheetWindow != nil) {
                NSWindow *host = watchdogHostWindow;
                NSWindow *sheet = watchdogSheetWindow;
                watchdogHostWindow = nil;
                watchdogSheetWindow = nil;
                if ([host attachedSheet] == sheet) {
                    [host endSheet:sheet returnCode:NSModalResponseAbort];
                }
            }
        }
    };
    if ([NSThread isMainThread]) {
        dismiss();
    } else {
        dispatch_async(dispatch_get_main_queue(), dismiss);
    }
}

static void hoxi_webview_watchdog_recover(WKWebView *view) {
    if (view == nil) return;
    pid_t pid = hoxi_webview_webcontent_pid(view);
    hoxiGoWebViewWatchdogDecision(1, (int)pid);
    if (pid > 1 && pid != getpid()) {
        // Ask the wedged WebContent process to exit so WebKit fires
        // webViewWebContentProcessDidTerminate: and runs our controlled reload.
        // If it is wedged in synchronous IPC and ignores SIGTERM, escalate to
        // SIGKILL after 2 seconds while verifying the PID still belongs to view.
        (void)kill(pid, SIGTERM);
        WKWebView *target = view;
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(2 * NSEC_PER_SEC)),
                       dispatch_get_main_queue(), ^{
            @autoreleasepool {
                if (target.window != nil &&
                    hoxi_webview_webcontent_pid(target) == pid &&
                    kill(pid, 0) == 0) {
                    (void)kill(pid, SIGKILL);
                }
            }
        });
        return;
    }
    [view stopLoading];
    [view reloadFromOrigin];
}

static void hoxi_webview_watchdog_present_sheet(WKWebView *view, int hungSecs) {
    if (view == nil || view.window == nil || watchdogSheetWindow != nil) {
        hoxiGoWebViewWatchdogPromptAborted();
        return;
    }
    NSWindow *win = view.window;
    if (win.attachedSheet != nil) {
        hoxiGoWebViewWatchdogPromptAborted();
        return;
    }

    char *cTitle = NULL;
    char *cMsg = NULL;
    char *cReload = NULL;
    char *cWait = NULL;
    hoxiGoWebViewWatchdogCopy(hungSecs, &cTitle, &cMsg, &cReload, &cWait);

    NSString *title = cTitle != NULL ? [NSString stringWithUTF8String:cTitle] : @"Interface Not Responding";
    NSString *msg = cMsg != NULL ? [NSString stringWithUTF8String:cMsg] : @"";
    NSString *reloadBtn = cReload != NULL ? [NSString stringWithUTF8String:cReload] : @"Reload UI";
    NSString *waitBtn = cWait != NULL ? [NSString stringWithUTF8String:cWait] : @"Keep Waiting";
    free(cTitle);
    free(cMsg);
    free(cReload);
    free(cWait);

    NSAlert *alert = [[[NSAlert alloc] init] autorelease];
    alert.alertStyle = NSAlertStyleWarning;
    alert.messageText = title;
    alert.informativeText = msg;
    [alert addButtonWithTitle:reloadBtn];
    [alert addButtonWithTitle:waitBtn];

    watchdogHostWindow = win;
    watchdogSheetWindow = alert.window;
    WKWebView *targetView = view;

    [alert beginSheetModalForWindow:win completionHandler:^(NSModalResponse returnCode) {
        @autoreleasepool {
            if (watchdogSheetWindow == alert.window) {
                watchdogHostWindow = nil;
                watchdogSheetWindow = nil;
            }
            if (returnCode == NSAlertFirstButtonReturn) {
                hoxi_webview_watchdog_recover(targetView);
            } else if (returnCode == NSAlertSecondButtonReturn) {
                hoxiGoWebViewWatchdogDecision(0, 0);
            }
        }
    }];
}

static void hoxi_webview_watchdog_step(void) {
    @autoreleasepool {
        WKWebView *view = hoxi_main_webview();
        BOOL ownSheetOpen = (watchdogSheetWindow != nil);
        BOOL eligible = hoxi_webview_watchdog_eligible(view, ownSheetOpen);
        unsigned long long seq = 0;
        int hungSecs = 0;
        int action = hoxiGoWebViewWatchdogTick(eligible ? 1 : 0, &seq, &hungSecs);
        if (action == 1 && view != nil) {
            unsigned long long probeSeq = seq;
            [view evaluateJavaScript:@"1" completionHandler:^(id result, NSError *error) {
                (void)result;
                if (error != nil) {
                    if (!([error.domain isEqualToString:WKErrorDomain] &&
                          error.code == WKErrorWebContentProcessTerminated)) {
                        hoxiGoWebViewWatchdogProbeCancelled(probeSeq);
                    }
                    return;
                }
                if (hoxiGoWebViewWatchdogPong(probeSeq) != 0) {
                    hoxi_webview_watchdog_dismiss_sheet();
                }
            }];
        } else if (action == 2 && view != nil) {
            hoxi_webview_watchdog_present_sheet(view, hungSecs);
        }
    }
}

void hoxi_webview_watchdog_start(void) {
    if (watchdogTimer != NULL) return;
    dispatch_queue_t main = dispatch_get_main_queue();
    watchdogTimer = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, main);
    dispatch_source_set_timer(watchdogTimer, dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC),
                              5 * NSEC_PER_SEC, NSEC_PER_SEC);
    dispatch_source_set_event_handler(watchdogTimer, ^{ hoxi_webview_watchdog_step(); });
    dispatch_resume(watchdogTimer);

    watchdogBecomeActiveObserver = [[NSNotificationCenter defaultCenter]
        addObserverForName:NSApplicationDidBecomeActiveNotification object:NSApp
        queue:[NSOperationQueue mainQueue] usingBlock:^(NSNotification *note) {
            (void)note;
            hoxi_webview_watchdog_step();
        }];
}

void hoxi_webview_watchdog_stop(void) {
    hoxi_webview_watchdog_dismiss_sheet();
    if (watchdogBecomeActiveObserver != nil) {
        [[NSNotificationCenter defaultCenter] removeObserver:watchdogBecomeActiveObserver];
        watchdogBecomeActiveObserver = nil;
    }
    if (watchdogTimer != NULL) {
        dispatch_source_cancel(watchdogTimer);
        dispatch_release(watchdogTimer);
        watchdogTimer = NULL;
    }
}
