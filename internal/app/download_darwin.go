//go:build darwin && cgo

package app

/*
#cgo LDFLAGS: -framework Cocoa -framework WebKit

#include <stdlib.h>

typedef int (*hoxi_webcontent_terminated_cb)(void);
typedef void (*hoxi_webcontent_responsiveness_cb)(int responsive);

void hoxi_webview_set_terminated_callback(hoxi_webcontent_terminated_cb cb);
void hoxi_webview_set_responsiveness_callback(hoxi_webcontent_responsiveness_cb cb);
void hoxi_webview_downloads_install(void);
char* hoxi_test_sanitize_download_filename(const char* suggested, const char* respSuggested, const char* mimeType);
int hoxi_test_is_attachment_disposition(const char* headerValue);
int hoxi_test_download_delegate_handles_termination(void);

extern int hoxiGoWebContentProcessDidTerminate(void);
extern void hoxiGoWebViewResponsivenessChanged(int responsive);
static void hoxi_register_default_terminated_callback(void) {
	hoxi_webview_set_terminated_callback(hoxiGoWebContentProcessDidTerminate);
	hoxi_webview_set_responsiveness_callback(hoxiGoWebViewResponsivenessChanged);
}
*/
import "C"

import "unsafe"

//export hoxiGoWebContentProcessDidTerminate
func hoxiGoWebContentProcessDidTerminate() C.int {
	return C.int(handleWebContentProcessTerminated())
}

func installNativeWebViewDownloads() {
	C.hoxi_register_default_terminated_callback()
	C.hoxi_webview_downloads_install()
}

func downloadDelegateHandlesTermination() bool {
	return C.hoxi_test_download_delegate_handles_termination() != 0
}

func sanitizeNativeDownloadFilename(suggested, responseSuggested, mimeType string) string {
	cSuggested := C.CString(suggested)
	defer C.free(unsafe.Pointer(cSuggested))
	cResp := C.CString(responseSuggested)
	defer C.free(unsafe.Pointer(cResp))
	cMime := C.CString(mimeType)
	defer C.free(unsafe.Pointer(cMime))
	out := C.hoxi_test_sanitize_download_filename(cSuggested, cResp, cMime)
	if out == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(out))
	return C.GoString(out)
}

func isAttachmentContentDisposition(header string) bool {
	cHeader := C.CString(header)
	defer C.free(unsafe.Pointer(cHeader))
	return C.hoxi_test_is_attachment_disposition(cHeader) != 0
}
