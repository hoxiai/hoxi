#import <Cocoa/Cocoa.h>

@interface ComputerFixture : NSObject <NSApplicationDelegate, NSTextFieldDelegate>
@property(nonatomic, strong) NSWindow *window;
@property(nonatomic, strong) NSTextField *field;
@property(nonatomic, copy) NSString *output;
@property(nonatomic) NSInteger clicks;
@property(nonatomic) BOOL background;
@property(nonatomic) BOOL activated;
@end

@implementation ComputerFixture
- (void)save {
    NSDictionary *state = @{ @"clicks": @(self.clicks), @"text": self.field.stringValue,
                             @"activated": @(self.activated || NSApp.isActive) };
    NSData *data = [NSJSONSerialization dataWithJSONObject:state options:0 error:nil];
    [data writeToFile:self.output atomically:YES];
}
- (void)clicked:(id)sender { self.clicks++; [self save]; }
- (void)applicationDidBecomeActive:(NSNotification *)notification {
    self.activated = YES;
    if (self.field) [self save];
}
- (void)controlTextDidChange:(NSNotification *)notification { [self save]; }
- (void)applicationDidFinishLaunching:(NSNotification *)notification {
    // AppKit routes Command+A through the standard Edit-menu responder action.
    NSMenu *menu = [NSMenu new];
    NSMenuItem *appItem = [[NSMenuItem alloc] initWithTitle:@"" action:nil keyEquivalent:@""];
    appItem.submenu = [[NSMenu alloc] initWithTitle:@"Computer Fixture"];
    [menu addItem:appItem];
    NSMenuItem *editItem = [[NSMenuItem alloc] initWithTitle:@"Edit" action:nil keyEquivalent:@""];
    editItem.submenu = [[NSMenu alloc] initWithTitle:@"Edit"];
    [editItem.submenu addItemWithTitle:@"Select All" action:@selector(selectAll:) keyEquivalent:@"a"];
    [menu addItem:editItem];
    NSApp.mainMenu = menu;
    self.window = [[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, 520, 280)
        styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable
        backing:NSBackingStoreBuffered defer:NO];
    self.window.title = @"Computer control fixture";
    self.field = [[NSTextField alloc] initWithFrame:NSMakeRect(40, 170, 420, 32)];
    self.field.stringValue = @"ready";
    self.field.accessibilityLabel = @"Fixture input";
    self.field.delegate = self;
    [self.window.contentView addSubview:self.field];
    NSButton *button = [[NSButton alloc] initWithFrame:NSMakeRect(40, 100, 170, 40)];
    button.title = @"Fixture click";
    button.bezelStyle = NSBezelStyleRounded;
    button.target = self;
    button.action = @selector(clicked:);
    [self.window.contentView addSubview:button];
    [self.window center];
    if (self.background) {
        [self.window orderBack:nil];
    } else {
        [self.window makeKeyAndOrderFront:nil];
        [NSApp activateIgnoringOtherApps:YES];
    }
    [self save];
    NSString *stop = [self.output stringByAppendingString:@".stop"];
    NSString *stopped = [self.output stringByAppendingString:@".stopped"];
    NSDate *expires = [NSDate dateWithTimeIntervalSinceNow:35];
    [NSTimer scheduledTimerWithTimeInterval:0.1 repeats:YES block:^(NSTimer *timer) {
        if ([[NSFileManager defaultManager] fileExistsAtPath:stop] || [expires timeIntervalSinceNow] <= 0) {
            [timer invalidate];
            [[NSData data] writeToFile:stopped atomically:YES];
            [NSApp terminate:nil];
        }
    }];
}
@end

int main(int argc, const char **argv) {
    @autoreleasepool {
        if (argc != 2 && argc != 3) return 1;
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
        ComputerFixture *fixture = [ComputerFixture new];
        fixture.background = argc == 3;
        fixture.output = [NSString stringWithUTF8String:argv[1]];
        NSApp.delegate = fixture;
        [NSApp run];
    }
}
