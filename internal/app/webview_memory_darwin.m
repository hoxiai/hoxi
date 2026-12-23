//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include <libproc.h>
#include <sys/resource.h>
#include <sys/sysctl.h>

extern WKWebView *hoxi_main_webview(void);
extern int hoxiGoWebViewMemory(unsigned long long footprint, int pressure);

// The renderer is an XPC service. Never guess its PID from a process name,
// or use the host's RSS as a substitute. WebKit's optional, non-public getter
// is read-only. If unavailable, use the public system pressure source alone.
pid_t hoxi_webview_webcontent_pid(WKWebView *view) {
    if (view == nil) return 0;
    SEL getter = NSSelectorFromString(@"_webProcessIdentifier");
    if (![view respondsToSelector:getter]) return 0;
    NSMethodSignature *signature = [view methodSignatureForSelector:getter];
    if (signature == nil || signature.numberOfArguments != 2 ||
        strcmp(signature.methodReturnType, @encode(pid_t)) != 0) return 0;
    pid_t (*readPID)(id, SEL) = (pid_t (*)(id, SEL))[view methodForSelector:getter];
    pid_t pid = readPID(view, getter);
    if (pid <= 1 || pid == getpid()) return 0;
    return pid;
}

static uint64_t hoxi_webview_footprint(WKWebView *view) {
    pid_t pid = hoxi_webview_webcontent_pid(view);
    if (pid <= 1) return 0;
    struct rusage_info_v2 info = {0};
    if (proc_pid_rusage(pid, RUSAGE_INFO_V2, (rusage_info_t *)&info) != 0) return 0;
    return info.ri_phys_footprint;
}

static dispatch_source_t memoryTimer;
static dispatch_source_t pressureSource;
static id willResignObserver;
static BOOL systemPressure;

static void hoxi_sample_webview_memory(void) {
    @autoreleasepool {
        WKWebView *view = hoxi_main_webview();
        if (view == nil || view.loading) return;
        int level = hoxiGoWebViewMemory(hoxi_webview_footprint(view), systemPressure);
        if (level < 0) return;
        // Send only a coarse level to the page, never a PID or system statistics.
        NSString *script = [NSString stringWithFormat:
            @"window.dispatchEvent(new CustomEvent('hoxi:renderer-memory',{detail:%d}))", level];
        [view evaluateJavaScript:script completionHandler:nil];
    }
}

void hoxi_webview_memory_start(void) {
    if (memoryTimer != NULL) return;
    dispatch_queue_t main = dispatch_get_main_queue();
    memoryTimer = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, main);
    dispatch_source_set_timer(memoryTimer, dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC),
                              5 * NSEC_PER_SEC, NSEC_PER_SEC);
    dispatch_source_set_event_handler(memoryTimer, ^{ hoxi_sample_webview_memory(); });
    dispatch_resume(memoryTimer);

    // Sample before losing focus as the background page may soon be throttled.
    // Focus alone doesn't mean the page is invisible. The page decides whether
    // to unmount rows using document.hidden.
    willResignObserver = [[NSNotificationCenter defaultCenter]
        addObserverForName:NSApplicationWillResignActiveNotification object:NSApp
        queue:[NSOperationQueue mainQueue] usingBlock:^(NSNotification *note) {
            hoxi_sample_webview_memory();
        }];

    pressureSource = dispatch_source_create(DISPATCH_SOURCE_TYPE_MEMORYPRESSURE, 0,
        DISPATCH_MEMORYPRESSURE_NORMAL | DISPATCH_MEMORYPRESSURE_WARN | DISPATCH_MEMORYPRESSURE_CRITICAL, main);
    if (pressureSource == NULL) return;
    dispatch_source_set_event_handler(pressureSource, ^{
        int vmLevel = 0;
        size_t vmLen = sizeof(vmLevel);
        if (sysctlbyname("kern.memorystatus_vm_pressure_level", &vmLevel, &vmLen, NULL, 0) == 0) {
            // 1 = NORMAL, 2 = WARN, 4 = CRITICAL; authoritative even when
            // DISPATCH_MEMORYPRESSURE_WARN | DISPATCH_MEMORYPRESSURE_NORMAL coalesce.
            systemPressure = (vmLevel >= 2);
        } else {
            unsigned long flags = dispatch_source_get_data(pressureSource);
            if ((flags & DISPATCH_MEMORYPRESSURE_NORMAL) != 0 &&
                (flags & DISPATCH_MEMORYPRESSURE_CRITICAL) == 0) {
                systemPressure = NO;
            } else {
                systemPressure = (flags & (DISPATCH_MEMORYPRESSURE_WARN | DISPATCH_MEMORYPRESSURE_CRITICAL)) != 0;
            }
        }
        hoxi_sample_webview_memory();
    });
    dispatch_resume(pressureSource);
}

void hoxi_webview_memory_stop(void) {
    if (willResignObserver != nil) {
        [[NSNotificationCenter defaultCenter] removeObserver:willResignObserver];
        willResignObserver = nil;
    }
    if (memoryTimer != NULL) {
        dispatch_source_cancel(memoryTimer);
        dispatch_release(memoryTimer);
        memoryTimer = NULL;
    }
    if (pressureSource != NULL) {
        dispatch_source_cancel(pressureSource);
        dispatch_release(pressureSource);
        pressureSource = NULL;
    }
    systemPressure = NO;
}
