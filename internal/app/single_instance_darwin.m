//go:build darwin && cgo

#import <Foundation/Foundation.h>
#include <dispatch/dispatch.h>
#include <stdlib.h>
#include <string.h>

extern void hoxiGoDarwinInstanceReady(void);

char *hoxi_darwin_native_temp_dir(void) {
    @autoreleasepool {
        NSString *tempDir = NSTemporaryDirectory();
        if (tempDir == nil) {
            return NULL;
        }
        const char *utf8 = [tempDir UTF8String];
        if (utf8 == NULL) {
            return NULL;
        }
        return strdup(utf8);
    }
}

void hoxi_darwin_send_second_instance(const char *uniqueID, const char *payload) {
    if (uniqueID == NULL || payload == NULL) {
        return;
    }
    @autoreleasepool {
        NSString *name = [NSString stringWithUTF8String:uniqueID];
        NSString *message = [NSString stringWithUTF8String:payload];
        if (name == nil || message == nil) {
            return;
        }
        [[NSDistributedNotificationCenter defaultCenter]
            postNotificationName:name
                          object:message
                        userInfo:nil
              deliverImmediately:YES];
    }
}

void hoxi_darwin_schedule_instance_ready(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        @autoreleasepool {
            hoxiGoDarwinInstanceReady();
        }
    });
}
