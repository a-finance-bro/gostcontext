#import <Cocoa/Cocoa.h>
#import <ApplicationServices/ApplicationServices.h>
#import <CoreGraphics/CoreGraphics.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <Vision/Vision.h>
#import <ImageIO/ImageIO.h>
#import <string.h>

#import "bridge.h"
#include "_cgo_export.h"

// Forward declarations so the tap/observer setup can use the AX helpers and the
// observer retarget, which are defined lower in the file.
static NSString *axString(AXUIElementRef el, CFStringRef attr);
static AXUIElementRef axElem(AXUIElementRef el, CFStringRef attr);
static NSString *axURL(AXUIElementRef el);
static void retargetAXObserver(pid_t pid);

// ---------------------------------------------------------------------------
// Event tap
// ---------------------------------------------------------------------------

static CFMachPortRef      gTap = NULL;
static CFRunLoopSourceRef gSource = NULL;
static CFRunLoopRef       gLoop = NULL;

static CGEventRef tapCallback(CGEventTapProxy proxy, CGEventType type,
                              CGEventRef event, void *ctx) {
    // The system disables a tap that blocks too long or on user input; re-arm it.
    if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
        if (gTap) CGEventTapEnable(gTap, true);
        return event;
    }
    CGPoint p = CGEventGetLocation(event);
    if (type == kCGEventLeftMouseDown || type == kCGEventRightMouseDown ||
        type == kCGEventOtherMouseDown) {
        gostOnEvent(1, p.x, p.y); // click (mouse down)
    } else if (type == kCGEventLeftMouseUp || type == kCGEventRightMouseUp) {
        gostOnEvent(3, p.x, p.y); // mouse up → selection / drag-end probe
    } else if (type == kCGEventScrollWheel) {
        gostOnEvent(2, p.x, p.y); // scroll tick (coalesced into scroll-end in Go)
    } else if (type == kCGEventKeyDown) {
        // We tap no general keystrokes — only the copy/cut chord, a high-signal
        // "this is the thing" gesture. keycode 8 = C, 7 = X (ANSI).
        CGEventFlags fl = CGEventGetFlags(event);
        int64_t kc = CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
        if ((fl & kCGEventFlagMaskCommand) && (kc == 8 || kc == 7)) {
            gostOnCopy();
        }
    }
    return event; // listen-only: pass the event through untouched
}

int gostStartEventTap(void) {
    if (gTap) return 0; // idempotent: install the tap once, reuse across sessions
    CGEventMask mask = CGEventMaskBit(kCGEventLeftMouseDown) |
                       CGEventMaskBit(kCGEventRightMouseDown) |
                       CGEventMaskBit(kCGEventOtherMouseDown) |
                       CGEventMaskBit(kCGEventLeftMouseUp) |
                       CGEventMaskBit(kCGEventRightMouseUp) |
                       CGEventMaskBit(kCGEventScrollWheel) |
                       CGEventMaskBit(kCGEventKeyDown);
    gTap = CGEventTapCreate(kCGSessionEventTap, kCGHeadInsertEventTap,
                            kCGEventTapOptionListenOnly, mask, tapCallback, NULL);
    if (!gTap) return -1; // no Accessibility permission
    gSource = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, gTap, 0);
    gLoop = CFRunLoopGetCurrent();
    CFRunLoopAddSource(gLoop, gSource, kCFRunLoopCommonModes);
    CGEventTapEnable(gTap, true);

    // App/focus switches emit no CGEvent, so observe them via NSWorkspace, and
    // retarget the per-app AX observer (below) at the newly-active app. Delivered
    // on the main run loop we already run.
    [[[NSWorkspace sharedWorkspace] notificationCenter]
        addObserverForName:NSWorkspaceDidActivateApplicationNotification
                    object:nil
                     queue:nil
                usingBlock:^(NSNotification *n) {
                    NSRunningApplication *a = n.userInfo[NSWorkspaceApplicationKey];
                    if (a) retargetAXObserver(a.processIdentifier);
                    gostOnFocus();
                }];

    // Observe the currently-frontmost app for in-app changes (window/tab/title,
    // selection, value) that fire no CGEvent.
    NSRunningApplication *front = [[NSWorkspace sharedWorkspace] frontmostApplication];
    if (front) retargetAXObserver(front.processIdentifier);
    return 0;
}

// ---------------------------------------------------------------------------
// Per-app Accessibility observer: catches in-app changes that emit no CGEvent —
// window/tab/title switches, text selection, and focused-field value edits.
// ---------------------------------------------------------------------------

static AXObserverRef  gAXObs = NULL;
static AXUIElementRef gAXApp = NULL;
static pid_t          gAXPid = 0;

static const CFStringRef kGostAXNotifs[] = {
    kAXFocusedWindowChangedNotification,
    kAXMainWindowChangedNotification,
    kAXTitleChangedNotification,
    kAXSelectedTextChangedNotification,
    kAXValueChangedNotification,
    kAXFocusedUIElementChangedNotification,
};
static const int kGostAXNotifCount = 6;

static void axObserverCallback(AXObserverRef obs, AXUIElementRef el,
                               CFStringRef notif, void *refcon) {
    NSString *n = (__bridge NSString *)notif;
    NSString *text = @"";

    // For selection/value, only care about the focused element (filters the
    // constant AXValueChanged noise from clocks, progress bars, etc.) and pass
    // the payload along.
    if ([n isEqualToString:(__bridge NSString *)kAXSelectedTextChangedNotification] ||
        [n isEqualToString:(__bridge NSString *)kAXValueChangedNotification]) {
        AXUIElementRef focused = gAXApp ? axElem(gAXApp, kAXFocusedUIElementAttribute) : NULL;
        BOOL isFocused = (focused && el && CFEqual(focused, el));
        if (focused) CFRelease(focused);
        if (!isFocused) return;

        CFStringRef attr = [n isEqualToString:(__bridge NSString *)kAXSelectedTextChangedNotification]
                               ? kAXSelectedTextAttribute
                               : kAXValueAttribute;
        NSString *s = axString(el, attr);
        if (s.length == 0) return; // empty selection / cleared value: skip
        if (s.length > 240) s = [s substringToIndex:240];
        text = s;
    }
    gostOnAXNotification((char *)n.UTF8String, (char *)text.UTF8String);
}

static void retargetAXObserver(pid_t pid) {
    if (pid <= 0 || pid == gAXPid) return;

    if (gAXObs) {
        CFRunLoopRemoveSource(CFRunLoopGetMain(), AXObserverGetRunLoopSource(gAXObs),
                              kCFRunLoopCommonModes);
        if (gAXApp) {
            for (int i = 0; i < kGostAXNotifCount; i++) {
                AXObserverRemoveNotification(gAXObs, gAXApp, kGostAXNotifs[i]);
            }
        }
        CFRelease(gAXObs);
        gAXObs = NULL;
    }
    if (gAXApp) {
        CFRelease(gAXApp);
        gAXApp = NULL;
    }
    gAXPid = pid;

    if (AXObserverCreate(pid, axObserverCallback, &gAXObs) != kAXErrorSuccess || !gAXObs) {
        gAXObs = NULL;
        return;
    }
    gAXApp = AXUIElementCreateApplication(pid);
    for (int i = 0; i < kGostAXNotifCount; i++) {
        AXObserverAddNotification(gAXObs, gAXApp, kGostAXNotifs[i], NULL);
    }
    CFRunLoopAddSource(CFRunLoopGetMain(), AXObserverGetRunLoopSource(gAXObs),
                       kCFRunLoopCommonModes);
}

static volatile int gStop = 0;

void gostRunLoop(void) {
    // Do NOT reset gStop here: Stop may have already fired from the stdin reader
    // before the loop starts, and we must honor it. gStop begins at 0.
    // Poll in short slices and re-check the stop flag, so a stop that races
    // ahead of the loop actually starting is never lost. The tap source lives in
    // the common modes, so it is serviced in the default mode we run here.
    while (!gStop) {
        CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0.25, false);
    }
}

void gostStopRunLoop(void) {
    gStop = 1;
    if (gLoop) CFRunLoopStop(gLoop); // wake the loop immediately if it is idle
}

void gostCursorPos(double *x, double *y) {
    CGEventRef e = CGEventCreate(NULL);
    CGPoint p = CGEventGetLocation(e);
    if (e) CFRelease(e);
    *x = p.x;
    *y = p.y;
}

// ---------------------------------------------------------------------------
// Accessibility context
// ---------------------------------------------------------------------------

// Copy a string-valued AX attribute as an autoreleased NSString (or nil).
static NSString *axString(AXUIElementRef el, CFStringRef attr) {
    if (!el) return nil;
    CFTypeRef v = NULL;
    if (AXUIElementCopyAttributeValue(el, attr, &v) == kAXErrorSuccess && v) {
        NSString *out = nil;
        if (CFGetTypeID(v) == CFStringGetTypeID()) {
            out = [(__bridge NSString *)v copy];
        }
        CFRelease(v);
        return out;
    }
    return nil;
}

// Copy an element-valued AX attribute (caller CFReleases the result).
static AXUIElementRef axElem(AXUIElementRef el, CFStringRef attr) {
    if (!el) return NULL;
    CFTypeRef v = NULL;
    if (AXUIElementCopyAttributeValue(el, attr, &v) == kAXErrorSuccess && v) {
        if (CFGetTypeID(v) == AXUIElementGetTypeID()) return (AXUIElementRef)v;
        CFRelease(v);
    }
    return NULL;
}

// Read a URL-valued AX attribute (Safari/Chromium web areas expose "AXURL").
static NSString *axURL(AXUIElementRef el) {
    if (!el) return nil;
    CFTypeRef v = NULL;
    if (AXUIElementCopyAttributeValue(el, CFSTR("AXURL"), &v) == kAXErrorSuccess && v) {
        NSString *out = nil;
        if (CFGetTypeID(v) == CFURLGetTypeID()) {
            out = [(__bridge NSURL *)v absoluteString];
        } else if (CFGetTypeID(v) == CFStringGetTypeID()) {
            out = [(__bridge NSString *)v copy];
        }
        CFRelease(v);
        return out;
    }
    return nil;
}

char *gostContextAt(double x, double y) {
    NSMutableDictionary *d = [NSMutableDictionary dictionary];

    AXUIElementRef sys = AXUIElementCreateSystemWide();
    AXUIElementRef el = NULL;
    AXError e = AXUIElementCopyElementAtPosition(sys, (float)x, (float)y, &el);
    if (e == kAXErrorSuccess && el) {
        NSString *role = axString(el, kAXRoleAttribute);
        if (role) d[@"role"] = role;

        // Best available text: value, then title, then description.
        NSString *text = axString(el, kAXValueAttribute);
        if (text.length == 0) text = axString(el, kAXTitleAttribute);
        if (text.length == 0) text = axString(el, kAXDescriptionAttribute);
        if (text.length > 0) {
            if (text.length > 240) text = [text substringToIndex:240];
            d[@"text"] = text;
        }

        // Owning window: prefer the direct window attr, else the top-level element.
        AXUIElementRef win = axElem(el, kAXWindowAttribute);
        if (!win) win = axElem(el, kAXTopLevelUIElementAttribute);
        if (win) {
            NSString *wt = axString(win, kAXTitleAttribute);
            if (wt) d[@"window"] = wt;
            NSString *url = axURL(win);
            if (!url) url = axURL(el); // some apps expose it on the web area itself
            if (url) d[@"url"] = url;
            CFRelease(win);
        }

        // Owning application via pid.
        pid_t pid = 0;
        if (AXUIElementGetPid(el, &pid) == kAXErrorSuccess && pid > 0) {
            NSRunningApplication *app =
                [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
            if (app.localizedName) d[@"app"] = app.localizedName;
            if (app.bundleIdentifier) d[@"bundle"] = app.bundleIdentifier;
        }
        CFRelease(el);
    }
    CFRelease(sys);

    NSData *jd = [NSJSONSerialization dataWithJSONObject:d options:0 error:nil];
    NSString *js = [[NSString alloc] initWithData:jd encoding:NSUTF8StringEncoding];
    const char *utf8 = js.UTF8String;
    return strdup(utf8 ? utf8 : "{}");
}

char *gostFrontmostContext(void) {
    NSMutableDictionary *d = [NSMutableDictionary dictionary];
    NSRunningApplication *app = [[NSWorkspace sharedWorkspace] frontmostApplication];
    if (app) {
        if (app.localizedName) d[@"app"] = app.localizedName;
        if (app.bundleIdentifier) d[@"bundle"] = app.bundleIdentifier;
        pid_t pid = app.processIdentifier;
        if (pid > 0) {
            AXUIElementRef ax = AXUIElementCreateApplication(pid);
            AXUIElementRef win = axElem(ax, kAXFocusedWindowAttribute);
            if (!win) win = axElem(ax, kAXMainWindowAttribute);
            if (win) {
                NSString *wt = axString(win, kAXTitleAttribute);
                if (wt) d[@"window"] = wt;
                NSString *url = axURL(win);
                if (url) d[@"url"] = url;
                CFRelease(win);
            }
            CFRelease(ax);
        }
    }
    NSData *jd = [NSJSONSerialization dataWithJSONObject:d options:0 error:nil];
    NSString *js = [[NSString alloc] initWithData:jd encoding:NSUTF8StringEncoding];
    const char *utf8 = js.UTF8String;
    return strdup(utf8 ? utf8 : "{}");
}

char *gostSelectedText(void) {
    AXUIElementRef sys = AXUIElementCreateSystemWide();
    AXUIElementRef focused = axElem(sys, kAXFocusedUIElementAttribute);
    NSString *sel = nil;
    if (focused) {
        sel = axString(focused, kAXSelectedTextAttribute);
        CFRelease(focused);
    }
    CFRelease(sys);
    if (sel.length > 240) sel = [sel substringToIndex:240];
    return strdup(sel.length ? sel.UTF8String : "");
}

char *gostClipboard(void) {
    NSString *s = [[NSPasteboard generalPasteboard] stringForType:NSPasteboardTypeString];
    if (s.length > 240) s = [s substringToIndex:240];
    return strdup(s.length ? s.UTF8String : "");
}

// ---------------------------------------------------------------------------
// Screenshot + on-device OCR (Apple Vision)
// ---------------------------------------------------------------------------

// Synchronously capture a w x h region centered on (x,y) via ScreenCaptureKit.
// Returns a retained CGImageRef (caller releases) or NULL. Blocks on the calling
// thread; safe because gostcontext calls this from a worker goroutine, never the
// main run-loop thread.
static CGImageRef captureRegion(double x, double y, double w, double h) {
    __block SCShareableContent *shared = nil;
    dispatch_semaphore_t sem = dispatch_semaphore_create(0);
    [SCShareableContent getShareableContentWithCompletionHandler:^(
                            SCShareableContent *content, NSError *error) {
        shared = content;
        dispatch_semaphore_signal(sem);
    }];
    dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC));
    if (!shared || shared.displays.count == 0) return NULL;

    // Pick the display under the cursor (fall back to the first).
    SCDisplay *disp = shared.displays.firstObject;
    for (SCDisplay *d in shared.displays) {
        if (CGRectContainsPoint(CGDisplayBounds(d.displayID), CGPointMake(x, y))) {
            disp = d;
            break;
        }
    }
    CGRect db = CGDisplayBounds(disp.displayID);

    SCContentFilter *filter = [[SCContentFilter alloc] initWithDisplay:disp
                                                      excludingWindows:@[]];
    SCStreamConfiguration *conf = [[SCStreamConfiguration alloc] init];
    // sourceRect is in points, relative to the display's top-left origin.
    conf.sourceRect = CGRectMake(x - db.origin.x - w / 2.0,
                                 y - db.origin.y - h / 2.0, w, h);
    conf.width = (size_t)(w * 2);  // 2x for crisp OCR on Retina and up-sample otherwise
    conf.height = (size_t)(h * 2);
    conf.showsCursor = NO;

    __block CGImageRef result = NULL;
    dispatch_semaphore_t sem2 = dispatch_semaphore_create(0);
    [SCScreenshotManager captureImageWithFilter:filter
                                  configuration:conf
                              completionHandler:^(CGImageRef img, NSError *error) {
        if (img) result = (CGImageRef)CGImageRetain(img);
        dispatch_semaphore_signal(sem2);
    }];
    dispatch_semaphore_wait(sem2, dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC));
    return result;
}

char *gostOCRAt(double x, double y, double w, double h, const char *pngPath) {
    CGImageRef img = captureRegion(x, y, w, h);
    if (!img) return strdup("");

    NSMutableArray<NSString *> *lines = [NSMutableArray array];
    VNImageRequestHandler *handler =
        [[VNImageRequestHandler alloc] initWithCGImage:img options:@{}];
    VNRecognizeTextRequest *req = [[VNRecognizeTextRequest alloc] init];
    req.recognitionLevel = VNRequestTextRecognitionLevelAccurate;
    req.usesLanguageCorrection = YES;
    NSError *err = nil;
    [handler performRequests:@[ req ] error:&err];
    if (!err) {
        for (VNRecognizedTextObservation *o in req.results) {
            VNRecognizedText *t = [[o topCandidates:1] firstObject];
            if (t.string.length) [lines addObject:t.string];
        }
    }

    if (pngPath && pngPath[0]) {
        NSURL *u = [NSURL fileURLWithPath:[NSString stringWithUTF8String:pngPath]];
        CGImageDestinationRef dst = CGImageDestinationCreateWithURL(
            (__bridge CFURLRef)u, (__bridge CFStringRef) @"public.png", 1, NULL);
        if (dst) {
            CGImageDestinationAddImage(dst, img, NULL);
            CGImageDestinationFinalize(dst);
            CFRelease(dst);
        }
    }
    CGImageRelease(img);

    NSString *joined = [lines componentsJoinedByString:@" · "];
    const char *utf8 = joined.UTF8String;
    return strdup(utf8 ? utf8 : "");
}
