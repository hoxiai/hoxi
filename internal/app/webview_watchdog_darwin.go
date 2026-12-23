//go:build darwin && cgo

package app

/*
#include <stdlib.h>

void hoxi_webview_watchdog_dismiss_sheet(void);
*/
import "C"

import "unsafe"

//export hoxiGoWebViewWatchdogTick
func hoxiGoWebViewWatchdogTick(eligible C.int, outSeq *C.ulonglong, outHungSecs *C.int) C.int {
	action, seq, hungSecs := handleWebViewWatchdogTick(eligible != 0)
	if outSeq != nil {
		*outSeq = C.ulonglong(seq)
	}
	if outHungSecs != nil {
		*outHungSecs = C.int(hungSecs)
	}
	return C.int(action)
}

//export hoxiGoWebViewWatchdogPong
func hoxiGoWebViewWatchdogPong(seq C.ulonglong) C.int {
	if handleWebViewWatchdogPong(uint64(seq)) {
		return 1
	}
	return 0
}

//export hoxiGoWebViewWatchdogProbeCancelled
func hoxiGoWebViewWatchdogProbeCancelled(seq C.ulonglong) {
	handleWebViewWatchdogProbeCancelled(uint64(seq))
}

//export hoxiGoWebViewWatchdogDecision
func hoxiGoWebViewWatchdogDecision(reload C.int, pid C.int) {
	handleWebViewWatchdogDecision(reload != 0, int(pid))
}

//export hoxiGoWebViewWatchdogPromptAborted
func hoxiGoWebViewWatchdogPromptAborted() {
	defaultWebViewWatchdog.recordPromptAborted()
}

//export hoxiGoWebViewWatchdogCopy
func hoxiGoWebViewWatchdogCopy(hungSecs C.int, outTitle, outMessage, outReloadBtn, outWaitBtn **C.char) {
	title, message, reloadBtn, waitBtn := webViewWatchdogAlertCopy(systemLocale(), int(hungSecs))
	if outTitle != nil {
		*outTitle = C.CString(title)
	}
	if outMessage != nil {
		*outMessage = C.CString(message)
	}
	if outReloadBtn != nil {
		*outReloadBtn = C.CString(reloadBtn)
	}
	if outWaitBtn != nil {
		*outWaitBtn = C.CString(waitBtn)
	}
}

//export hoxiGoWebViewResponsivenessChanged
func hoxiGoWebViewResponsivenessChanged(responsive C.int) {
	if responsive == 0 {
		handleWebViewUnresponsiveSignal()
		return
	}
	if handleWebViewResponsiveSignal() {
		dismissNativeWebViewWatchdogSheet()
	}
}

func dismissNativeWebViewWatchdogSheet() {
	C.hoxi_webview_watchdog_dismiss_sheet()
}

// Suppress unused import warning when unsafe is referenced only by generated cgo helpers.
var _ = unsafe.Pointer(nil)
